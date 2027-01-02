"""Offline evaluation: run a task handler over labelled samples and report agreement (architecture §10.3 "效果评测").

Input is JSONL, one sample per line (blank lines and lines starting with `#` are skipped):

    {"id": "p-001", "requirements": "...", "submission": "...", "round": 1,
     "source_url": "https://..." | null, "material_count": 1, "label": "pass"}

A sample has the shape of a real submission with one evidence item (owner brief 2026-12-31 (3) item 2): `submission`
is its body, `source_url` the link field and `material_count` the number of uploaded files, and the two fields agree
with the text (a text that says "see the attachment" has `material_count` ≥ 1). Both default to empty (null, 0) for
older files; the committed files give them on every line (tests/test_evals.py).

Each sample goes through the real pre-check handler (`handle_precheck`: same prompt, caps, schema check and repair
call as production) with an in-memory content source, so the only thing that differs from production is the
transport. The model is whatever config selects (`YT_AI_PROVIDER`); with the fake provider every answer is "pass",
which makes the report the always-pass baseline.

Agreement = samples whose prediction equals the label / all samples. A sample that ends in `ai.task_failed`
(`INVALID_OUTPUT`, `MODEL_UNAVAILABLE`, `BUDGET_EXHAUSTED`) counts as a disagreement and is listed by error code.
The report holds ids, labels, predictions, error codes and token counts, never the sample text or the reasons
(both may be user text; AGENTS.md §8). The one exception is `explain` (yt_ai/evals/explain.py), allowed for a
synthetic sample file only: each sample line then also carries the model's `reasons`.
"""

from __future__ import annotations

import asyncio
import json
from collections import Counter
from collections.abc import Awaitable, Callable, Iterable
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, StringConstraints, ValidationError

from ..budget import BudgetGuard
from ..config import Settings
from ..content import FakeContentSource, PrecheckInput, PrecheckItem
from ..engine import Task, TaskContext, utc_now
from ..errors import TaskFailed
from ..providers import Provider
from ..tasks.precheck import PROMPT_VERSION, handle_precheck
from .interval import wilson95

Sleep = Callable[[float], Awaitable[None]]
LABELS = ("pass", "fail")
# Fixed fake ids: the handler only echoes them. ULID-shaped so the result payload stays contract-shaped.
_BOUNTY_ID = "01HZZZZZZZZZZZZZZZZZZZZZB1"
_SUBMISSION_ID = "01HZZZZZZZZZZZZZZZZZZZZZS1"


class SampleError(ValueError):
    """A sample file line is malformed. The message names the line number, never its content."""


class PrecheckSample(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)

    id: Annotated[str, StringConstraints(min_length=1, max_length=64, pattern=r"^[A-Za-z0-9._-]+$")]
    requirements: str
    submission: str
    round: Annotated[int, Field(ge=1, le=3)] = 1
    source_url: Annotated[str, StringConstraints(max_length=2048)] | None = None
    material_count: Annotated[int, Field(ge=0, le=5)] = 0  # api/internal.openapi.yaml PrecheckInput.items[]
    label: Literal["pass", "fail"]


def load_samples(lines: Iterable[str]) -> list[PrecheckSample]:
    out: list[PrecheckSample] = []
    seen: set[str] = set()
    for n, line in enumerate(lines, start=1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        try:
            s = PrecheckSample.model_validate_json(line)
        except ValidationError as e:
            fields = sorted({".".join(str(p) for p in err["loc"]) or "line" for err in e.errors()})
            raise SampleError(f"line {n}: invalid sample ({', '.join(fields)})") from None
        if s.id in seen:
            raise SampleError(f"line {n}: duplicate id {s.id}")
        seen.add(s.id)
        out.append(s)
    if not out:
        raise SampleError("no samples")
    return out


def load_file(path: Path) -> list[PrecheckSample]:
    with path.open(encoding="utf-8") as f:
        return load_samples(f)


@dataclass(frozen=True)
class SampleResult:
    id: str
    label: str
    predicted: str | None  # None when the task failed
    agree: bool
    error_code: str | None
    tokens_in: int
    tokens_out: int
    calls: int  # model calls that returned, repair included


@dataclass
class EvalReport:
    task: str
    prompt_version: str
    model: str
    results: list[SampleResult] = field(default_factory=list)
    explain: bool = False
    reasons: dict[str, list[str]] = field(default_factory=dict)  # explain only: id -> the model's reasons
    run: int | None = None  # --repeat: which run (1..N) these lines belong to; None for a single run
    samples_sha256: str | None = None  # SHA-256 of the evals file (set by the CLI, interval.file_sha256)

    @property
    def total(self) -> int:
        return len(self.results)

    @property
    def agreed(self) -> int:
        return sum(r.agree for r in self.results)

    @property
    def agreement(self) -> float:
        return self.agreed / self.total if self.total else 0.0

    def summary(self) -> dict[str, object]:
        confusion = {lab: {p: 0 for p in (*LABELS, "error")} for lab in LABELS}
        for r in self.results:
            confusion[r.label][r.predicted or "error"] += 1
        return {
            "task": self.task,
            "prompt_version": self.prompt_version,
            "model": self.model,
            "samples_sha256": self.samples_sha256,
            "samples": self.total,
            "agreed": self.agreed,
            "agreement": round(self.agreement, 4),
            "agreement_wilson95": wilson95(self.agreed, self.total),  # report only, never a gate
            "confusion": confusion,  # label -> predicted -> count
            "errors": dict(sorted(Counter(r.error_code for r in self.results if r.error_code).items())),
            "tokens_in": sum(r.tokens_in for r in self.results),
            "tokens_out": sum(r.tokens_out for r in self.results),
            "repairs": sum(max(r.calls - 1, 0) for r in self.results),
        }

    def lines(self) -> list[str]:
        """One JSON line per sample, then the summary line. Safe to print: no sample text, no reasons (unless
        `explain`, synthetic files only)."""
        out = []
        for r in self.results:
            line: dict[str, object] = asdict(r)
            if self.explain:
                line["reasons"] = self.reasons.get(r.id, [])
            out.append(self._dump("sample", line))
        out.append(self._dump("summary", self.summary()))
        return out

    def _dump(self, key: str, value: object) -> str:
        return json.dumps({key: value, **({"run": self.run} if self.run is not None else {})}, ensure_ascii=False)


async def run_precheck(
    samples: Iterable[PrecheckSample],
    settings: Settings,
    provider: Provider,
    sleep: Sleep = asyncio.sleep,
    *,
    explain: bool = False,
) -> EvalReport:
    """Run every sample through `handle_precheck`, one at a time, with the production retry, budget and caps.
    `explain`: keep the model's reasons; only for a synthetic file (the caller checks, `explain.is_synthetic`)."""
    budget = BudgetGuard(
        {"precheck": settings.daily_budget_precheck, "summary": settings.daily_budget_summary}, utc_now
    )
    report = EvalReport(task="precheck", prompt_version=PROMPT_VERSION, model="", explain=explain)
    for s in samples:
        # A sample's `submission` is one evidence item; the stance does not change what the pre-check asks.
        item = PrecheckItem("support", s.submission, s.source_url, s.material_count)
        inp = PrecheckInput(_BOUNTY_ID, _SUBMISSION_ID, s.round, s.requirements, (item,))
        content = FakeContentSource(prechecks={_SUBMISSION_ID: inp})
        task = Task(
            event_type="ai.precheck_requested",
            name="precheck",
            task_id=f"eval-{s.id}",
            aggregate_id=_BOUNTY_ID,
            payload={
                "task_id": f"eval-{s.id}",
                "bounty_id": _BOUNTY_ID,
                "submission_id": _SUBMISSION_ID,
                "round": s.round,
            },
            request_id=None,
        )
        ctx = TaskContext(task, settings, provider, content, budget, utc_now, sleep, call_grace_s=2.0)
        predicted: str | None = None
        code: str | None = None
        try:
            res = await handle_precheck(task, ctx)
            predicted = str(res.payload["result"])
            if explain:
                report.reasons[s.id] = [str(r) for r in res.payload["reasons"]]
        except TaskFailed as e:
            code = e.code.value
        report.model = report.model or ctx.model
        report.results.append(
            SampleResult(
                id=s.id,
                label=s.label,
                predicted=predicted,
                agree=predicted == s.label,
                error_code=code,
                tokens_in=ctx.tokens_in,
                tokens_out=ctx.tokens_out,
                calls=ctx.calls,
            )
        )
    return report

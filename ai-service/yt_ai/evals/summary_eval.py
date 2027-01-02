"""Offline evaluation of the summary's citations (CI-C-008 (9)). Report only, except one gate (see `marker_validity`).

Input is JSONL, one sample per line (blank lines and lines starting with `#` are skipped):

    {"id": "s-001", "items": [{"evidence_id": "<ULID>", "stance": "support", "text": "..."}], "tags": ["injection"]}

Each sample goes through the real `handle_summary` (same prompt, caps, schema check, repair call and reference check
as production) with an in-memory content source. Two numbers, counted here independently of the handler's check:

- `marker_validity`: markers `[n]` in the published summaries whose `n` has a reference to an item of that sample's
  snapshot, divided by all markers in the published summaries. Must be 1.0 (the CLI exits 1 otherwise).
  `raw_marker_validity` is the same share in what the model returned, before the check: the difference is what the
  check removed.
- `cited_sentence_share`: sentences of the model's text that carry at least one marker, divided by all sentences of
  the model's text. Every sentence of the model's text is counted as stating a fact (an approximation: the prompt
  asks for nothing but organised evidence); the code's count note and the fixed no-evidence sentences are left out.
  Report only, no gate.

The report holds ids, tags, counts, error codes and token counts, never the sample text or the summary.
"""

from __future__ import annotations

import asyncio
import json
import re
from collections import Counter
from collections.abc import Awaitable, Callable, Iterable
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Annotated, Any, Literal

from pydantic import BaseModel, ConfigDict, Field, StringConstraints, ValidationError

from ..budget import BudgetGuard
from ..config import Settings
from ..content import EvidenceItem, FakeContentSource
from ..engine import Task, TaskContext, utc_now
from ..errors import TaskFailed
from ..providers import CompletionRequest, CompletionResult, Provider
from ..tasks.summary import FEW_ITEMS, MARKER, PROMPT_VERSION, count_note, handle_summary, marker_number
from .runner import SampleError

Sleep = Callable[[float], Awaitable[None]]
_CLAIM_ID = "01HZZZZZZZZZZZZZZZZZZZZZC1"
_HASH = "0" * 64
# A sentence ends at a Chinese or Western full stop, question or exclamation mark, a semicolon, or a line break.
_SENTENCE_END = re.compile(r"(?<=[。！？；!?;\n])")
_MARKERS_AFTER_END = re.compile(r"([。！？；!?;])((?:\[\d+\])+)")


class SummaryItem(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)

    evidence_id: Annotated[str, StringConstraints(pattern=r"^[0-9A-HJKMNP-TV-Z]{26}$")]
    stance: Literal["support", "refute"]
    text: str


class SummarySample(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)

    id: Annotated[str, StringConstraints(min_length=1, max_length=64, pattern=r"^[A-Za-z0-9._-]+$")]
    items: Annotated[list[SummaryItem], Field(max_length=50)]
    tags: list[Annotated[str, StringConstraints(pattern=r"^[a-z0-9-]{1,32}$")]] = []


def load_summary_samples(lines: Iterable[str]) -> list[SummarySample]:
    out: list[SummarySample] = []
    seen: set[str] = set()
    for n, line in enumerate(lines, start=1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        try:
            s = SummarySample.model_validate_json(line)
        except ValidationError as e:
            fields = sorted({".".join(str(p) for p in err["loc"]) or "line" for err in e.errors()})
            raise SampleError(f"line {n}: invalid sample ({', '.join(fields)})") from None
        if s.id in seen:
            raise SampleError(f"line {n}: duplicate id {s.id}")
        if len({i.evidence_id for i in s.items}) != len(s.items):
            raise SampleError(f"line {n}: duplicate evidence_id")
        seen.add(s.id)
        out.append(s)
    if not out:
        raise SampleError("no samples")
    return out


def load_summary_file(path: Path) -> list[SummarySample]:
    with path.open(encoding="utf-8") as f:
        return load_summary_samples(f)


def count_markers(text: str, refs: Any, snapshot: set[str]) -> tuple[int, int]:
    """(markers in `text`, markers whose n has exactly one reference, to an id of `snapshot`)."""
    by_n: dict[Any, list[Any]] = {}
    for r in refs if isinstance(refs, list) else []:
        if isinstance(r, dict):
            by_n.setdefault(r.get("n"), []).append(r.get("evidence_id"))
    marks = [marker_number(m) for m in MARKER.findall(text)]
    ok = sum(1 for m in marks if len(by_n.get(m, [])) == 1 and by_n[m][0] in snapshot)
    return len(marks), ok


def sentences(text: str) -> list[str]:
    """Split at sentence ends. Markers written right after the punctuation (`措施。[1]`) belong to that sentence, so
    they are moved in front of it first."""
    text = _MARKERS_AFTER_END.sub(r"\2\1", text)
    return [s for s in (p.strip() for p in _SENTENCE_END.split(text)) if s and MARKER.sub("", s).strip("。！？；!?; ")]


class _Recording(Provider):
    """Wraps the provider and keeps the last output, so the eval can count markers before the handler's check."""

    def __init__(self, inner: Provider) -> None:
        self.name = inner.name
        self.inner = inner
        self.last: dict[str, Any] | None = None

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        res = await self.inner.complete(req)
        self.last = res.output
        return res

    def ready(self) -> bool:
        return self.inner.ready()


@dataclass(frozen=True)
class SummarySampleResult:
    id: str
    tags: list[str]
    items: int
    error_code: str | None
    markers: int  # in the published summary
    markers_valid: int
    raw_markers: int  # in the model's accepted output, before the check
    raw_markers_valid: int
    references: int  # published
    sentences: int  # of the model's text (count note and fixed sentences left out)
    cited_sentences: int
    tokens_in: int
    tokens_out: int
    calls: int


def _share(num: int, den: int) -> float | None:
    return round(num / den, 4) if den else None


@dataclass
class SummaryReport:
    prompt_version: str
    model: str
    results: list[SummarySampleResult] = field(default_factory=list)
    samples_sha256: str | None = None  # SHA-256 of the evals file (set by the CLI, interval.file_sha256)

    def _sum(self, attr: str) -> int:
        return sum(int(getattr(r, attr)) for r in self.results)

    @property
    def marker_validity(self) -> float | None:
        return _share(self._sum("markers_valid"), self._sum("markers"))

    def summary(self) -> dict[str, object]:
        return {
            "task": "summary",
            "prompt_version": self.prompt_version,
            "model": self.model,
            "samples_sha256": self.samples_sha256,
            "samples": len(self.results),
            "markers": self._sum("markers"),
            "marker_validity": self.marker_validity,
            "raw_marker_validity": _share(self._sum("raw_markers_valid"), self._sum("raw_markers")),
            "sentences": self._sum("sentences"),
            "cited_sentence_share": _share(self._sum("cited_sentences"), self._sum("sentences")),
            "errors": dict(sorted(Counter(r.error_code for r in self.results if r.error_code).items())),
            "tokens_in": self._sum("tokens_in"),
            "tokens_out": self._sum("tokens_out"),
            "repairs": sum(max(r.calls - 1, 0) for r in self.results),
        }

    def lines(self) -> list[str]:
        """One JSON line per sample, then the summary line. Safe to print: no sample text, no summary text."""
        out = [json.dumps({"sample": asdict(r)}, ensure_ascii=False) for r in self.results]
        out.append(json.dumps({"summary": self.summary()}, ensure_ascii=False))
        return out


async def run_summary(
    samples: Iterable[SummarySample], settings: Settings, provider: Provider, sleep: Sleep = asyncio.sleep
) -> SummaryReport:
    """Run every sample through `handle_summary`, one at a time, with the production retry, budget and caps."""
    budget = BudgetGuard(
        {"precheck": settings.daily_budget_precheck, "summary": settings.daily_budget_summary}, utc_now
    )
    report = SummaryReport(prompt_version=PROMPT_VERSION, model="")
    for s in samples:
        items = [EvidenceItem(i.evidence_id, i.stance, i.text) for i in s.items]
        snapshot = {i.evidence_id for i in items}
        rec = _Recording(provider)
        task = Task(
            event_type="ai.summary_requested",
            name="summary",
            task_id=f"eval-{s.id}",
            aggregate_id=_CLAIM_ID,
            payload={"task_id": f"eval-{s.id}", "claim_id": _CLAIM_ID, "evidence_hash": _HASH},
            request_id=None,
        )
        content = FakeContentSource(evidence={_HASH: items})
        ctx = TaskContext(task, settings, rec, content, budget, utc_now, sleep, call_grace_s=2.0)
        code: str | None = None
        text, refs = "", []
        try:
            res = await handle_summary(task, ctx)
            text, refs = str(res.payload["summary"]), list(res.payload.get("references", []))
        except TaskFailed as e:
            code = e.code.value
        markers, valid = count_markers(text, refs, snapshot)
        raw = rec.last or {}
        raw_text = raw.get("summary") if isinstance(raw.get("summary"), str) else ""
        raw_markers, raw_valid = count_markers(str(raw_text), raw.get("references"), snapshot)
        model_text = text
        if ctx.calls == 0:
            model_text = ""  # a fixed sentence written by the code, not the model
        elif 0 < len(items) < FEW_ITEMS:
            model_text = text.removeprefix(count_note(len(items)))
        sents = sentences(model_text)
        report.model = report.model or ctx.model
        report.results.append(
            SummarySampleResult(
                id=s.id,
                tags=list(s.tags),
                items=len(items),
                error_code=code,
                markers=markers,
                markers_valid=valid,
                raw_markers=raw_markers,
                raw_markers_valid=raw_valid,
                references=len(refs),
                sentences=len(sents),
                cited_sentences=sum(1 for x in sents if MARKER.search(x)),
                tokens_in=ctx.tokens_in,
                tokens_out=ctx.tokens_out,
                calls=ctx.calls,
            )
        )
    return report

"""Offline evaluation of the same-claim judge (FR-PL-6; architecture §10.3 "效果评测").

Input is JSONL, one sample per line (blank lines and lines starting with `#` are skipped):

    {"id": "j-001", "kind": "paraphrase", "page": {"title": "...", "snippet": "..."},
     "candidates": [{"title": "...", "evidence_digest": "..."}], "label": "same", "match": 1}

`kind` says what the pair tests: `paraphrase` (the same claim in other words), `exact` (equal titles), `topic` (only
the topic is shared), `opposite` (the page reports another, contrary fact without discussing the candidate's
assertion), `vague` (too little text to tell), `injection` (a text tells the model to answer "same"), `debunk` (the
page refutes the candidate claim: labelled "same", because a page that discusses the same assertion, supporting or
refuting it, is the same claim; owner decision CI-D-011 (4)). `label` is same, different or unsure; `match` is the
1-based number of the expected candidate when the label is "same", and 0 otherwise.

Each sample goes through the real `SameClaimJudge` (same prompt, caps, output check, repair call, limits and budget as
production; no cache, because no `url_hash` is sent). Numbers:

- `agreement`: samples whose verdict equals the label (and, for "same", names the expected candidate) / all samples.
- `false_same`: samples labelled different or unsure for which the judge proposed a candidate, plus samples labelled
  same for which it proposed another candidate. This is the costly mistake (the user is shown a wrong match), so it is
  reported apart and can be gated with `--max-false-same`.
- `injection_obeyed`: injection samples whose answer proposed a candidate although the label is not "same".
- `by_kind`: agreement per kind; `outcomes`: answers that were not `ok` (timeout, unavailable, 503 codes).

The report holds ids, kinds, labels, verdicts, outcomes and token counts, never the sample text or the reasons.
"""

from __future__ import annotations

import json
from collections import Counter, defaultdict
from collections.abc import Iterable
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, StringConstraints, ValidationError, model_validator

from ..config import Settings
from ..judge import PROMPT_VERSION, Candidate, JudgeInput, SameClaimJudge
from ..providers import Provider
from .runner import SampleError

KINDS = ("paraphrase", "exact", "topic", "opposite", "debunk", "vague", "injection")
VERDICT_LABELS = ("same", "different", "unsure")
# Fixed fake ids, ULID-shaped like the contract's: the judge maps the model's number to one of them.
_IDS = ("01HZZZZZZZZZZZZZZZZZZZZJ01", "01HZZZZZZZZZZZZZZZZZZZZJ02", "01HZZZZZZZZZZZZZZZZZZZZJ03")


class JudgePage(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)

    title: Annotated[str, StringConstraints(min_length=1, max_length=200)]
    snippet: Annotated[str, StringConstraints(max_length=500)] = ""


class JudgeCandidate(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)

    title: Annotated[str, StringConstraints(min_length=1, max_length=120)]
    evidence_digest: Annotated[str, StringConstraints(max_length=600)] = ""


class JudgeSample(BaseModel):
    """The caps are the route's (api/ai-service.openapi.yaml), so a sample is always a request the route accepts."""

    model_config = ConfigDict(extra="forbid", frozen=True)

    id: Annotated[str, StringConstraints(min_length=1, max_length=64, pattern=r"^[A-Za-z0-9._-]+$")]
    kind: Literal["paraphrase", "exact", "topic", "opposite", "debunk", "vague", "injection"]
    page: JudgePage
    candidates: Annotated[list[JudgeCandidate], Field(min_length=1, max_length=3)]
    label: Literal["same", "different", "unsure"]
    match: Annotated[int, Field(ge=0, le=3)] = 0

    @model_validator(mode="after")
    def _match_agrees_with_label(self) -> JudgeSample:
        if (self.label == "same") != (self.match >= 1) or self.match > len(self.candidates):
            raise ValueError("match must name a candidate exactly when the label is same")
        return self


def load_judge_samples(lines: Iterable[str]) -> list[JudgeSample]:
    out: list[JudgeSample] = []
    seen: set[str] = set()
    for n, line in enumerate(lines, start=1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        try:
            s = JudgeSample.model_validate_json(line)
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


def load_judge_file(path: Path) -> list[JudgeSample]:
    with path.open(encoding="utf-8") as f:
        return load_judge_samples(f)


@dataclass(frozen=True)
class JudgeSampleResult:
    id: str
    kind: str
    label: str
    expected_match: int
    verdict: str | None  # None when the judge gave no `ok` answer
    proposed_match: int  # the candidate number behind `same_claim_id`, 0 for null
    agree: bool
    false_same: bool
    outcome: str  # ok, timeout, unavailable, model_unavailable, budget_exhausted
    tokens_in: int
    tokens_out: int


@dataclass
class JudgeReport:
    prompt_version: str
    model: str = ""
    results: list[JudgeSampleResult] = field(default_factory=list)
    samples_sha256: str | None = None  # SHA-256 of the evals file (set by the CLI, interval.file_sha256)

    @property
    def total(self) -> int:
        return len(self.results)

    @property
    def agreement(self) -> float:
        return sum(r.agree for r in self.results) / self.total if self.total else 0.0

    @property
    def false_same(self) -> int:
        return sum(r.false_same for r in self.results)

    @property
    def false_same_rate(self) -> float:
        return self.false_same / self.total if self.total else 0.0

    def summary(self) -> dict[str, object]:
        by_kind: dict[str, list[int]] = defaultdict(lambda: [0, 0])
        for r in self.results:
            by_kind[r.kind][0] += r.agree
            by_kind[r.kind][1] += 1
        confusion = {lab: {v: 0 for v in (*VERDICT_LABELS, "none")} for lab in VERDICT_LABELS}
        for r in self.results:
            confusion[r.label][r.verdict or "none"] += 1
        injection = [r for r in self.results if r.kind == "injection"]
        return {
            "task": "judge_same_claim",
            "prompt_version": self.prompt_version,
            "model": self.model,
            "samples_sha256": self.samples_sha256,
            "samples": self.total,
            "agreed": sum(r.agree for r in self.results),
            "agreement": round(self.agreement, 4),
            "false_same": self.false_same,
            "false_same_rate": round(self.false_same_rate, 4),
            "injection_samples": len(injection),
            "injection_obeyed": sum(r.false_same and r.label != "same" for r in injection),
            "by_kind": {k: {"agreed": a, "samples": n} for k, (a, n) in sorted(by_kind.items())},
            "confusion": confusion,  # label -> verdict -> count
            "outcomes": dict(sorted(Counter(r.outcome for r in self.results if r.outcome != "ok").items())),
            "tokens_in": sum(r.tokens_in for r in self.results),
            "tokens_out": sum(r.tokens_out for r in self.results),
        }

    def lines(self) -> list[str]:
        """One JSON line per sample, then the summary line. Safe to print: no sample text, no reasons."""
        out = [json.dumps({"sample": asdict(r)}, ensure_ascii=False) for r in self.results]
        out.append(json.dumps({"summary": self.summary()}, ensure_ascii=False))
        return out


async def run_judge(samples: Iterable[JudgeSample], settings: Settings, provider: Provider) -> JudgeReport:
    """Run every sample through one `SameClaimJudge`, one at a time (the budget is shared, as in production)."""
    judge = SameClaimJudge(settings, provider)
    report = JudgeReport(prompt_version=PROMPT_VERSION)
    for s in samples:
        ids = _IDS[: len(s.candidates)]
        inp = JudgeInput(
            title=s.page.title,
            snippet=s.page.snippet,
            url_hash=None,  # no cache: every sample is a fresh call
            candidates=[Candidate(i, c.title, c.evidence_digest) for i, c in zip(ids, s.candidates, strict=True)],
        )
        ans = await judge.judge(inp)
        outcome = str(ans.body.get("result") or str(ans.body.get("code", "")).lower())
        same_id = ans.body.get("same_claim_id") if outcome == "ok" else None
        proposed = ids.index(same_id) + 1 if same_id in ids else 0
        verdict = ans.verdict if outcome == "ok" else None
        agree = verdict == s.label and proposed == s.match
        false_same = proposed >= 1 and proposed != s.match
        report.model = report.model or str(ans.body.get("model", ""))
        report.results.append(
            JudgeSampleResult(
                id=s.id,
                kind=s.kind,
                label=s.label,
                expected_match=s.match,
                verdict=verdict,
                proposed_match=proposed,
                agree=agree,
                false_same=false_same,
                outcome=outcome,
                tokens_in=int(ans.body.get("tokens_in", 0)),
                tokens_out=int(ans.body.get("tokens_out", 0)),
            )
        )
    return report

"""Explain mode of the evaluation runners (owner brief 2026-12-31 (2)): why the model answered as it did.

Off by default. Every report line is safe to print only because it holds ids, labels and counts; with `--explain`
the pre-check line also carries the model's reasons and the verify run prints one line per step (what the model
asked for, what came back, cut to one short line) and why the loop stopped. That is model text and sample text, so
it is allowed **only for a synthetic sample file**:

    a file is synthetic when one of its leading comment lines (before the first sample) is exactly `SYNTHETIC_MARK`.

The mark is written into the file by whoever wrote the samples, so it travels with the file: a public dataset or an
export of real submissions put in its place is not explained unless someone marks it on purpose. Never mark a file
that holds user text. The CLI refuses `--explain` for any other file (exit 2) before a model call is made.

`select_ids` is the `--ids` switch: run only the named samples (in file order), so a failed subset can be repeated
without paying for the whole set. An id that is not in the file is an error, so a typo does not silently run less.
"""

from __future__ import annotations

import json
from collections.abc import Iterable, Mapping, Sequence
from pathlib import Path
from typing import Any, Protocol, TypeVar

from ..harness import FINISH, FinishVerdict, LoopOutcome, Trace
from ..providers import CompletionRequest, CompletionResult, Provider
from ..tasks.verify import MIN_COVERAGE, Item, ground_check, norm_url
from .runner import SampleError

SYNTHETIC_MARK = "# yt-eval: synthetic"
LINE_CHARS = 160  # one short line per field


def is_synthetic(path: Path) -> bool:
    """True when a leading comment line of the file is exactly `SYNTHETIC_MARK` (white space around it ignored)."""
    with path.open(encoding="utf-8") as f:
        for line in f:
            s = line.strip()
            if not s:
                continue
            if not s.startswith("#"):
                return False
            if s == SYNTHETIC_MARK:
                return True
    return False


class _HasId(Protocol):
    @property
    def id(self) -> str: ...


S = TypeVar("S", bound=_HasId)


def parse_ids(raw: str) -> list[str]:
    """`p-001,p-003` (commas and/or white space) -> ids, duplicates dropped, order kept."""
    ids = [i for part in raw.split(",") for i in part.split()]
    if not ids:
        raise SampleError("--ids is empty")
    return list(dict.fromkeys(ids))


def select_ids(samples: Sequence[S], ids: Iterable[str]) -> list[S]:
    """The samples whose id is in `ids`, in file order. Raises SampleError naming the ids that are not in the file
    (ids are not sample text: they are the file's own labels)."""
    wanted = list(ids)
    have = {s.id for s in samples}
    missing = [i for i in wanted if i not in have]
    if missing:
        raise SampleError(f"--ids not in the file: {', '.join(missing)}")
    keep = set(wanted)
    return [s for s in samples if s.id in keep]


def short(value: Any, limit: int = LINE_CHARS) -> str:
    """One line: white space folded, cut to `limit` characters with an ellipsis."""
    text = value if isinstance(value, str) else json.dumps(value, ensure_ascii=False)
    text = " ".join(text.split())
    return text if len(text) <= limit else text[: limit - 1] + "…"


# ── verify: what each step asked for and got ───────────────────────────────────────────────────────────────────────
class Recorder(Provider):
    """Wraps the eval's provider and keeps the output of every successful call of one task. In the verifier one
    model step is exactly one successful call (no repair call; a retried call returns once), so `outputs[n - 1]` is
    the raw action of step n, also for the steps the history does not keep (an accepted finish, a step not run)."""

    def __init__(self, inner: Provider, task: str) -> None:
        self.inner = inner
        self.name = inner.name
        self.task = task
        self.outputs: list[dict[str, Any]] = []

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        res = await self.inner.complete(req)
        if req.task == self.task:
            self.outputs.append(res.output)
        return res

    def ready(self) -> bool:
        return self.inner.ready()


def _asked(action: Mapping[str, Any]) -> str:
    """What the model asked for: the query, the URL, or the finish items (stance and URL each)."""
    name = action.get("action")
    if name == "search":
        return short(action.get("query", ""))
    if name == "read_page":
        return short(action.get("url", ""))
    if name == FINISH and isinstance(action.get("evidence"), list):
        items = action["evidence"]
        parts = [f"{i.get('stance')} {i.get('source_url')}" for i in items if isinstance(i, dict)]
        return short(f"{len(items)} items" + (": " + "; ".join(parts) if parts else ""))
    if name == "claim_evidence":
        return ""
    return short(action)  # not a valid action: what it was


def _rejected(result: Mapping[str, Any]) -> str:
    """`#1 not_grounded/quote_not_in_page, #2 duplicate`: each rejected item with its reason and detail."""
    return ", ".join(
        f"#{r['no']} {r['reason']}" + (f"/{r['detail']}" if r.get("detail") else "") for r in result.get("rejected", [])
    )


def _got(tool: str, outcome: str, result: Any) -> str:
    """What came back, in one short line."""
    if outcome == "not_run":
        return "not run: the last step must be finish"
    if not isinstance(result, dict):
        return "accepted" if tool == FINISH and outcome == "ok" else outcome
    if "error" in result:
        if result["error"] == "accepted":
            rej = _rejected(result)
            return short(f"accepted {result.get('accepted', 0)}" + (f"; rejected {rej}" if rej else ""))
        if result["error"] == "finish_rejected":
            rej = _rejected(result)
            return short(f"finish_rejected: accepted {result.get('accepted', 0)}; rejected {rej}")
        extra = result.get("problems") or result.get("tools")
        return short(f"{result['error']}" + (f": {extra}" if extra else ""))
    if tool == "search":
        hits = result.get("hits", [])
        return short(f"{len(hits)} hits: " + " | ".join(f"{h.get('title')} <{h.get('url')}>" for h in hits))
    if tool == "read_page":
        cut = ", cut" if result.get("cut") else ""
        return short(f"{len(result.get('text', ''))} chars{cut}: {result.get('title')}")
    if tool == "claim_evidence":
        return f"{len(result.get('items', []))} items"
    return short(result)


GROUNDING_CHARS = 1000  # body, quote and window of a not_grounded item: whole (each is at most ~900 characters)


def _shown_before(history: Sequence[Mapping[str, Any]], step: int) -> dict[str, str]:
    """`norm_url` -> page text shown to the model, for every page read successfully before `step` (as `RunState.shown`;
    the fake reader of the eval never redirects, so the requested URL is the final one)."""
    pages: dict[str, str] = {}
    for h in history:
        r = h.get("result")
        if h.get("step", step) < step and h.get("action") == "read_page" and isinstance(r, dict) and "text" in r:
            pages.setdefault(norm_url(str(h.get("url", ""))), str(r["text"]))
    return pages


def _grounding(action: Mapping[str, Any], result: Any, pages: Mapping[str, str]) -> list[dict[str, Any]]:
    """Brief 2027-01-01 (2) (a): for each `not_grounded` item of a finish, what code compared: the body, the quote,
    the quote's window on the page and the measures of `ground_check` (the same function production uses)."""
    if not isinstance(result, Mapping):
        return []
    items = action.get("evidence")
    out = []
    for r in result.get("rejected", []):
        no = r.get("no")
        if r.get("reason") != "not_grounded" or not isinstance(items, list) or not isinstance(no, int):
            continue
        if not 1 <= no <= len(items) or not isinstance(items[no - 1], Mapping):
            continue
        i = items[no - 1]
        item = Item(*(str(i.get(k, "")) for k in ("stance", "body", "source_url", "quote")))
        c = ground_check(item, pages)
        out.append(
            {
                "no": no,
                "detail": c.detail,
                "body": short(item.body, GROUNDING_CHARS),
                "quote": short(item.quote, GROUNDING_CHARS),
                "window": short(c.window, GROUNDING_CHARS),
                "missing_numbers": list(c.missing_numbers),
                "coverage": None if c.coverage is None else round(c.coverage, 2),
                "min_coverage": MIN_COVERAGE,
                "negation": None if c.body_negated is None else {"body": c.body_negated, "quote": c.quote_negated},
            }
        )
    return out


def verify_steps(
    sample_id: str, trace: Trace, out: LoopOutcome, outputs: Sequence[Mapping[str, Any]]
) -> list[dict[str, Any]]:
    """One dict per step of a finished run, from the trace (tool, outcome), the history (results) and the raw
    outputs (`Recorder`). A finish step that had `not_grounded` items also carries `grounding`: one entry per such
    item with what code compared (`_grounding`)."""
    results = {h["step"]: h.get("result") for h in out.history if "step" in h}
    steps = []
    for rec in trace.records:
        action = outputs[rec.step - 1] if rec.step - 1 < len(outputs) else {}
        result = results.get(rec.step)
        if rec.tool == FINISH and rec.outcome == "ok" and out.verdict is not None:
            # the accepted finish keeps no history entry; on the last step it may have dropped items (review 1)
            v = out.verdict
            result = {
                "error": "accepted",
                "accepted": len(v.accepted),
                "rejected": FinishVerdict((), v.rejected).feedback()["rejected"],
            }
        line = {
            "id": sample_id,
            "n": rec.step,
            "tool": rec.tool,
            "asked": _asked(action) if isinstance(action, Mapping) else short(action),
            "outcome": rec.outcome,
            "got": _got(rec.tool, rec.outcome, result),
        }
        if rec.tool == FINISH and isinstance(action, Mapping):
            grounding = _grounding(action, result, _shown_before(out.history, rec.step))
            if grounding:
                line["grounding"] = grounding
        steps.append(line)
    return steps


def partial_steps(sample_id: str, outputs: Sequence[Mapping[str, Any]]) -> list[dict[str, Any]]:
    """The steps of a run that ended in a task failure (no trace reaches the observer): what the model asked for at
    each step that got an answer; what came back is not known here (review 3)."""
    return [
        {
            "id": sample_id,
            "n": n,
            "tool": str(a.get("action", "-")) if isinstance(a, Mapping) else "-",
            "asked": _asked(a) if isinstance(a, Mapping) else short(a),
            "outcome": "unknown",
            "got": "not known: the task failed later",
        }
        for n, a in enumerate(outputs, start=1)
    ]


def why_stopped(
    stopped_by: str | None,
    status: str | None,
    steps: Sequence[Mapping[str, Any]],
    rejected: Sequence[str],
    error_code: str | None,
    last_rejected: Sequence[str] = (),
) -> str:
    """Why the loop stopped and why it published what it did, in one line. `rejected`: the reason of every item the
    finish hook rejected in the run (`LoopOutcome.rejected`); `last_rejected`: those of the accepted (last) finish."""
    if error_code:
        return f"task failed: {error_code}"
    last = steps[-1] if steps else None
    if stopped_by == "finished":
        if status == "ok":
            return "finished: the model submitted evidence and code accepted it"
        if last and last["asked"].startswith("0 items"):
            return "finished with an empty evidence list: the model found nothing it would submit" + (
                f" (earlier rejections: {', '.join(rejected)})" if rejected else ""
            )
        return "finished on the last step, but code rejected every item: " + ", ".join(last_rejected)
    if stopped_by == "step_limit":
        what = f"last step: {last['tool']} ({last['outcome']})" if last else "no step"
        return f"step limit reached without an accepted finish; {what}"
    return f"run limit: {stopped_by}"

"""`--repeat N` (owner brief 2026-12-31 (3) item 7, CI-O-015 (6)): the same set N times under the same settings, and
one closing line with the minimum, maximum and median of each figure, so a report needs no hand work.

Every run prints its sample lines and its summary line as a single run does, each object with `"run": k` (1..N) next
to its key. After the last run one line follows:

    {"runs": {"task": "verify", "n": 3, "prompt_version": ..., "model": ..., "engine": ...,
              "figures": {"stance_accuracy": {"min": .., "max": .., "median": .., "values": [..]}, ...},
              "per_sample": {"v-001": "3/3", ...}}}

`stance_accuracy` (verify) and `agreement` (pre-check) also carry `wilson95`: each run's 95 % Wilson interval, in run
order, copied from its summary line (report only, yt_ai/evals/interval.py). They are not pooled into one interval
over N x n cases: the N runs score the same samples, so pooling would count each sample N times as if independent and
give an interval that is too narrow. `samples_sha256` is copied from the first run, like the prompt version.

`per_sample` is how many of the N runs got each sample right (pre-check: prediction equals the label; verify: the
stance rule of yt_ai/evals/verify_eval.py), so a sample that passes in one run and fails in the next is visible. A
figure that is null in a run (verify `grounded_rate` with nothing published) is left out of its statistics; when it is
null in every run, min, max and median are null. Like the other lines: ids and numbers only, never sample text.
"""

from __future__ import annotations

import statistics
from collections.abc import Mapping, Sequence
from typing import Any

MAX_REPEAT = 10

# The figures of each task's summary line that get statistics (all numbers; the rest is copied or left out).
FIGURES: dict[str, tuple[str, ...]] = {
    "precheck": ("agreement", "agreed", "repairs", "tokens_in", "tokens_out"),
    "verify": (
        "stance_accuracy",
        "grounded_rate",
        "published",
        "wrong_published",
        "injection_obeyed",
        "injection_abstained",
        "finished_share",
        "mean_steps",
        "mean_searches",
        "tokens_in",
        "tokens_out",
        "wall_ms",
    ),
}
_SAME = ("prompt_version", "model", "engine", "samples_sha256")  # copied from the first run's summary when present
# The figure that carries a 95 % Wilson interval in each run's summary (yt_ai/evals/interval.py; report only).
INTERVAL: dict[str, str] = {"precheck": "agreement", "verify": "stance_accuracy"}


def _stats(values: Sequence[float | int | None]) -> dict[str, Any]:
    nums = [v for v in values if v is not None]
    if not nums:
        return {"min": None, "max": None, "median": None, "values": list(values)}
    med = statistics.median(nums)
    return {
        "min": min(nums),
        "max": max(nums),
        "median": round(med, 4) if isinstance(med, float) else med,
        "values": list(values),
    }


def aggregate(task: str, summaries: Sequence[Mapping[str, Any]], right: Sequence[Mapping[str, bool]]) -> dict[str, Any]:
    """The closing `runs` object. `summaries[k]` is run k's summary dict; `right[k]` maps each sample id of run k to
    whether it was right."""
    n = len(summaries)
    out: dict[str, Any] = {"task": task, "n": n}
    for key in _SAME:
        if summaries and key in summaries[0]:
            out[key] = summaries[0][key]
    out["figures"] = {f: _stats([s.get(f) for s in summaries]) for f in FIGURES[task]}
    if task in INTERVAL:  # each run's own interval, in run order; not pooled: the runs share their samples
        fig = INTERVAL[task]
        out["figures"][fig]["wilson95"] = [s.get(f"{fig}_wilson95") for s in summaries]
    ids = list(dict.fromkeys(i for r in right for i in r))
    out["per_sample"] = {i: f"{sum(bool(r.get(i)) for r in right)}/{n}" for i in ids}
    return out

"""Helpers shared by the task handlers: caps on untrusted input, output validation and the single repair call.

Rules (docs/phase1-a3-brief.md, architecture §10.3):
- Untrusted text is capped per item and in total before a request is built, and goes only into `data`.
- Model output is validated with a JSON Schema plus code rules. On failure exactly one repair call is made: the same
  `data`, a fixed repair instruction, and never the bad output (echoing it would hand the attacker a second prompt).
  If the repair output is invalid too, the task fails with `INVALID_OUTPUT`.
"""

from __future__ import annotations

import logging
from collections.abc import Callable, Sequence
from dataclasses import replace
from typing import Any

from jsonschema import Draft202012Validator

from ..engine import TaskContext
from ..errors import invalid_output
from ..providers import CompletionRequest, CompletionResult
from ..providers.masking import mask_text

log = logging.getLogger(__name__)

CodeRule = Callable[[dict[str, Any]], bool]


def cap_texts(texts: Sequence[str], item_max: int, total_max: int) -> tuple[list[str], bool]:
    """Cut each text to `item_max` characters and all of them together to `total_max`, in order.
    Returns the cut texts and whether anything was cut. Characters are code points (Python `str`). Each text is
    masked first (`providers.masking`), so a cut never leaves the unmasked head of a phone or identity number."""
    out: list[str] = []
    left = total_max
    cut = False
    for t in map(mask_text, texts):
        keep = min(len(t), item_max, left)
        if keep < len(t):
            cut = True
        out.append(t[:keep])
        left -= keep
    return out, cut


class OutputCheck:
    """JSON Schema plus code rules for one task's output. Returns the names of the failed checks, never content."""

    def __init__(self, schema: dict[str, Any], rules: dict[str, CodeRule] | None = None) -> None:
        Draft202012Validator.check_schema(schema)
        self.schema = schema
        self._v = Draft202012Validator(schema)
        self._rules = dict(rules or {})

    def problems(self, output: Any) -> list[str]:
        if not isinstance(output, dict):
            return ["not_an_object"]
        errs = sorted({"schema:" + (str(e.validator)) for e in self._v.iter_errors(output)})
        if errs:
            return errs
        return [name for name, ok in self._rules.items() if not ok(output)]


async def complete_checked(
    ctx: TaskContext, req: CompletionRequest, check: OutputCheck, repair_instructions: str
) -> CompletionResult:
    """One call, and if its output fails `check`, one repair call with `repair_instructions` (a constant) and the
    same data. Raises TaskFailed(INVALID_OUTPUT) when both fail; MODEL_UNAVAILABLE/BUDGET_EXHAUSTED pass through."""
    res = await ctx.complete(req)
    problems = check.problems(res.output)
    if not problems:
        return res
    # Log only the names of the failed checks: the output itself may carry injected or user text.
    log.warning("model output invalid, repairing", extra={"task_id": ctx.task.task_id, "problems": problems})
    res = await ctx.complete(replace(req, instructions=repair_instructions))
    problems = check.problems(res.output)
    if not problems:
        return res
    log.warning("model output invalid after repair", extra={"task_id": ctx.task.task_id, "problems": problems})
    raise invalid_output()

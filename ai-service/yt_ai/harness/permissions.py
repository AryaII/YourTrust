"""Harness part 3, *permissions and sandbox*: what one run may do, and how much.

- Allowlist: the `ToolRegistry` of the agent is the whole list (the verifier: `search`, `read_page`,
  `claim_evidence`, plus `finish`). The model cannot name anything else; there is no shell, no file, no network
  access except through a tool.
- Sandbox of the tools themselves: `read_page` opens only public http(s) addresses and re-checks every redirect
  (yt_ai/pages.py); `search` goes through the search router (cache, fallback, per-task limit); `claim_evidence` is
  a read-only internal route.
- Per-run limits (`RunLimits`): model steps, tokens in + out, wall time. They are checked before each step; the one
  that is reached is `stopped_by`. A step in progress is not cut, so one step can pass the wall time or the token cap.
  Per-tool quotas are `QuotaHook`s (part 4).
- The daily budget per task type (`yt_ai/budget.py`) is checked before every model call by the task context; when it
  runs out mid-run the model step raises `StopRun("budget")`.
"""

from __future__ import annotations

from dataclasses import dataclass


class StopRun(Exception):
    """Raised by a model step to end the run with `reason` (one of `stopped_by`), for example the daily budget."""

    def __init__(self, reason: str) -> None:
        super().__init__(reason)
        self.reason = reason


@dataclass(frozen=True)
class RunLimits:
    max_steps: int
    max_tokens: int
    max_wall_s: float

    def stop_reason(self, elapsed_s: float, tokens: int) -> str | None:
        if elapsed_s >= self.max_wall_s:
            return "timeout"
        if tokens >= self.max_tokens:
            return "budget"
        return None

    def last_step(self, steps_done: int) -> bool:
        return steps_done + 1 >= self.max_steps

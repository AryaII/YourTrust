"""Harness part 4, *hooks*: code that runs around the model's choices.

- `PreToolHook`: runs before a validated tool call. It returns an error code or a mapping with one (fed back to the
  model as the step's result, the tool does not run) or None. Hooks for one tool run in order; the first error wins.
  Used for limits (`QuotaHook`) and for refusing repeated work (for example a page already read).
- `FinishHook`: runs when the model calls `finish`. It returns a `FinishVerdict`: the items it accepts and the ones it
  rejects with a reason. While steps remain, any rejection sends the model back with the reasons (the step's result)
  so it can fix or remove those items; on the last step the rejected items are dropped and the accepted ones are the
  result. The verifier's finish hook is the grounding check (yt_ai/tasks/verify.py).
"""

from __future__ import annotations

from collections.abc import Mapping, Sequence
from dataclasses import dataclass, field
from typing import Any, Protocol


class PreToolHook(Protocol):
    """`before` returns None (the tool runs), an error code (the step's result is `{"error": code}`), or a mapping with
    an `error` key and more fixed fields that tell the model what to do instead (the step's result as it is; for
    example where the earlier answer is). Never text from a tool or a page."""

    def before(self, name: str, args: Mapping[str, Any]) -> str | Mapping[str, Any] | None: ...


@dataclass(frozen=True)
class Rejected:
    no: int  # 1-based position of the item in the model's finish call
    reason: str  # a fixed code
    key: str = ""  # what the rejection is about (for the verifier: the source URL), for `process`, never sent back
    detail: str = ""  # a fixed code that says what to correct (sent back with `reason`); never published


@dataclass(frozen=True)
class FinishVerdict:
    accepted: Sequence[Any] = ()
    rejected: Sequence[Rejected] = ()

    def feedback(self) -> dict[str, Any]:
        """The step result that sends the model back: counts, reasons and what to correct (`detail`), nothing the model
        wrote."""
        return {
            "error": "finish_rejected",
            "accepted": len(self.accepted),
            "rejected": [
                {"no": r.no, "reason": r.reason, **({"detail": r.detail} if r.detail else {})} for r in self.rejected
            ],
        }


class FinishHook(Protocol):
    async def check(self, args: Mapping[str, Any]) -> FinishVerdict: ...


@dataclass
class QuotaHook:
    """At most `limit` calls of `tool` per run; the next one is refused with `code` without running."""

    tool: str
    limit: int
    code: str
    used: int = field(default=0)

    @property
    def left(self) -> int:
        return max(0, self.limit - self.used)

    def before(self, name: str, args: Mapping[str, Any]) -> str | None:
        if name != self.tool:
            return None
        if self.used >= self.limit:
            return self.code
        self.used += 1
        return None

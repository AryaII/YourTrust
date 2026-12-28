"""Harness part 8, *tracing*: one record per step, logged at once under `trace_id`.

The same records are the source of the run's counts (`Trace.count`), so the `process` summary on the bounty page
and the log lines can never disagree. A record holds the tool, log-safe arguments (the agent decides what is safe:
the verifier logs a URL but only the length and a hash of a query), the outcome code, the result size, the step's
tokens and its time. Never a tool result, page text or anything the model wrote beyond those arguments.
"""

from __future__ import annotations

import logging
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from typing import Any

log = logging.getLogger("yt_ai.harness")


@dataclass(frozen=True)
class StepRecord:
    step: int
    tool: str  # a tool name, or "-" when the output named none
    args: Mapping[str, Any]
    outcome: str  # "ok" or an error code
    result_chars: int
    tokens_in: int
    tokens_out: int
    ms: int


@dataclass
class Trace:
    trace_id: str
    task_id: str
    records: list[StepRecord] = field(default_factory=list)

    def add(self, rec: StepRecord) -> None:
        self.records.append(rec)
        log.info(
            "agent step",
            extra={
                "task_id": self.task_id,
                "trace_id": self.trace_id,
                "step": rec.step,
                "tool": rec.tool,
                "tool_args": dict(rec.args),
                "outcome": rec.outcome,
                "result_chars": rec.result_chars,
                "tokens_in": rec.tokens_in,
                "tokens_out": rec.tokens_out,
                "ms": rec.ms,
            },
        )

    @property
    def steps(self) -> int:
        return len(self.records)

    def count(self, tool: str, outcomes: Iterable[str] = ("ok",)) -> int:
        wanted = set(outcomes)
        return sum(1 for r in self.records if r.tool == tool and r.outcome in wanted)

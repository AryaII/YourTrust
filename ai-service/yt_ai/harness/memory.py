"""Harness parts 6 and 7, *memory and handoff* and *sub-agents*.

Memory and handoff. A run keeps nothing after it ends except its result event and its trace in the logs. A retry
(the pre-check returned the AI's submission, `ai.verify_requested` with `attempt` + 1) receives exactly a `Handoff`:
the attempt number and the pre-check's reasons (`feedback`). It does not receive the previous run's history, model
outputs, reasoning or trace: the new run starts from the claim, searches again and must address the reasons. Why:
the reasons are the only part another agent has checked; carrying the old reasoning forward would carry its mistakes
forward too, and it would let text from an old page steer a new run. The returned items themselves come with the
verifier's input (`VerifyInput.previous_items`, CI-D-015 (2)); they are not shown to the model either: the finish hook
uses them in code to drop an item repeated unchanged (`duplicate`).

Sub-agents. None in this version. The verifier is one agent with one context. The pre-check is a separate agent
with its own prompt and its own context (yt_ai/tasks/precheck.py): it is reached only through the bounty's state
(the server turns `ai.verify_completed` into a submission, then requests the pre-check like for a human), and it sees
the submission only, never this run's history or trace (owner decision 2026-12-28 (6)).
"""

from __future__ import annotations

from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any


@dataclass(frozen=True)
class Handoff:
    attempt: int = 1  # 1 on publish, + 1 per pre-check return (at most 3)
    feedback: tuple[str, ...] = ()  # the pre-check's reasons for the return; empty on the first attempt

    @classmethod
    def from_task(cls, payload: Mapping[str, Any]) -> Handoff:
        return cls(int(payload.get("attempt", 1)), tuple(str(f) for f in payload.get("feedback", [])))

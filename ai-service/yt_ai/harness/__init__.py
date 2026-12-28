"""A small agent harness of our own (no agent framework), owner brief 2026-12-28 (3). The verifier
(yt_ai/tasks/verify.py) is its first user; a later agent can reuse it with its own tools, hooks and prompt.

The eight parts, one module each (README "Agent harness"):
1. loop          `loop.AgentLoop`: turns and stop conditions (finished, step_limit, budget, timeout)
2. tools         `tools.ToolRegistry`: a schema per tool; bad output is an error fed back, never a crash
3. permissions   `permissions`: the allowlist, the tools' own sandbox, `RunLimits`, the daily budget (`StopRun`)
4. hooks         `hooks`: pre-tool hooks (`QuotaHook`, ...) and the finish hook (`FinishVerdict`)
5. context       `context`: cut tool results, shorten old ones when the history nears its limit
6. memory        `memory.Handoff`: what a retry receives (attempt, feedback) and what it does not
7. sub-agents    none; the pre-check is a separate agent reached through the bounty's state (`memory`)
8. tracing       `trace.Trace`: one record and one log line per step; counts for `process` come from it
"""

from __future__ import annotations

from .context import cut, fit_history
from .hooks import FinishHook, FinishVerdict, PreToolHook, QuotaHook, Rejected
from .loop import AgentLoop, LoopOutcome, LoopState
from .memory import Handoff
from .permissions import RunLimits, StopRun
from .tools import FINISH, Tool, ToolCall, ToolError, ToolRegistry
from .trace import StepRecord, Trace

__all__ = [
    "FINISH",
    "AgentLoop",
    "FinishHook",
    "FinishVerdict",
    "Handoff",
    "LoopOutcome",
    "LoopState",
    "PreToolHook",
    "QuotaHook",
    "Rejected",
    "RunLimits",
    "StepRecord",
    "StopRun",
    "Tool",
    "ToolCall",
    "ToolError",
    "ToolRegistry",
    "Trace",
    "cut",
    "fit_history",
]

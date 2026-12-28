"""Harness part 1, *loop*: the turn loop and its stop conditions.

One turn: check the run limits (part 3) -> ask the model for one action -> parse it with the registry (part 2) ->
either feed an error back, or run the pre-tool hooks (part 4) and the tool, or, for `finish`, run the finish hook.
Every turn is one trace record (part 8) and one history entry (part 5 decides what of it the model sees next turn).

Stop conditions (`stopped_by`):
- `finished`: the model called `finish` and the finish hook accepted it (on the last step whatever it accepts);
- `step_limit`: the last step was used for anything but an accepted `finish` (that action is not run);
- `budget`: the run's token cap was reached before a step, or the model step raised `StopRun("budget")`;
- `timeout`: the run's wall time was reached before a step.
Errors of the model's own making (not an action, unknown tool, bad arguments, a refused tool, a rejected finish) never
stop the run: they are the step's result and cost a step.
"""

from __future__ import annotations

import json
from collections.abc import Awaitable, Callable, Mapping, Sequence
from dataclasses import dataclass, field
from datetime import datetime
from typing import Any

from .hooks import FinishHook, FinishVerdict, PreToolHook, Rejected
from .permissions import RunLimits, StopRun
from .tools import FINISH, ToolCall, ToolError, ToolRegistry
from .trace import StepRecord, Trace


@dataclass
class LoopState:
    """What a model step may read: the history so far, the steps used and whether this is the last step."""

    history: list[dict[str, Any]] = field(default_factory=list)
    steps: int = 0
    last: bool = False


@dataclass
class LoopOutcome:
    stopped_by: str
    verdict: FinishVerdict | None  # the accepted finish, None when the run stopped without one
    rejected: list[Rejected]  # every rejection of every finish call in the run
    history: list[dict[str, Any]]


ModelStep = Callable[[LoopState], Awaitable[Any]]  # returns the model's raw output (any JSON value)
Clock = Callable[[], datetime]
Tokens = Callable[[], tuple[int, int]]  # tokens in and out used by the run so far
LogArgs = Callable[[str, Mapping[str, Any]], Mapping[str, Any]]  # tool, args -> what may be logged


@dataclass
class AgentLoop:
    registry: ToolRegistry
    finish_hook: FinishHook
    limits: RunLimits
    trace: Trace
    clock: Clock
    tokens: Tokens
    log_args: LogArgs
    pre_hooks: Sequence[PreToolHook] = ()

    async def run(self, model: ModelStep) -> LoopOutcome:
        state = LoopState()
        started = self.clock()
        rejected: list[Rejected] = []
        while True:
            elapsed = (self.clock() - started).total_seconds()
            reason = self.limits.stop_reason(elapsed, sum(self.tokens()))
            if reason:
                return LoopOutcome(reason, None, rejected, state.history)
            state.last = self.limits.last_step(state.steps)
            mark = (self.clock(), *self.tokens())
            try:
                output = await model(state)
            except StopRun as s:
                return LoopOutcome(s.reason, None, rejected, state.history)
            state.steps += 1

            def record(tool: str, args: Mapping[str, Any], outcome: str, result: Any) -> None:
                self._record(
                    state.steps,
                    mark,  # noqa: B023 (called within the same turn)
                    tool,
                    args,
                    outcome,
                    result,
                )

            parsed = self.registry.parse(output)
            if isinstance(parsed, ToolError):
                result = parsed.result(self.registry.names)
                record(parsed.name or "-", {}, parsed.code, result)
                state.history.append({"step": state.steps, "action": parsed.name, "result": result})
                if state.last:
                    return LoopOutcome("step_limit", None, rejected, state.history)
                continue
            call: ToolCall = parsed
            if call.name == FINISH:
                verdict = await self.finish_hook.check(call.args)
                rejected.extend(verdict.rejected)
                if verdict.rejected and not state.last:  # send the model back with the reasons
                    result = verdict.feedback()
                    record(FINISH, self.log_args(FINISH, call.args), "finish_rejected", result)
                    # the model's own finish stays in the history (as data), so the item numbers in the result
                    # refer to something it can see; each model step is a fresh request (review 2, finding 1)
                    state.history.append({"step": state.steps, "action": FINISH, **call.args, "result": result})
                    continue
                record(FINISH, self.log_args(FINISH, call.args), "ok", None)
                return LoopOutcome("finished", verdict, rejected, state.history)
            if state.last:  # the last step must finish; anything else is not run
                record(call.name, self.log_args(call.name, call.args), "not_run", None)
                return LoopOutcome("step_limit", None, rejected, state.history)
            refused = next((e for h in self.pre_hooks if (e := h.before(call.name, call.args))), None)
            if refused:
                result = {"error": refused}
            else:
                run = self.registry.get(call.name).run
                assert run is not None  # only FINISH has none
                result = await run(call.args)
            record(call.name, self.log_args(call.name, call.args), str(result.get("error", "ok")), result)
            state.history.append({"step": state.steps, "action": call.name, **call.args, "result": result})

    def _record(
        self, step: int, mark: tuple[datetime, int, int], tool: str, args: Mapping[str, Any], outcome: str, result: Any
    ) -> None:
        t0, in0, out0 = mark
        in1, out1 = self.tokens()
        ms = max(0, int((self.clock() - t0).total_seconds() * 1000))
        size = len(json.dumps(result, ensure_ascii=False)) if result is not None else 0
        self.trace.add(StepRecord(step, tool, args, outcome, size, in1 - in0, out1 - out0, ms))

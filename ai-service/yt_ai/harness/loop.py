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
class Turn:
    """What one turn decided after the model answered: `stopped_by` set ends the run (with `verdict` on `finished`)."""

    rejected: list[Rejected] = field(default_factory=list)
    stopped_by: str | None = None
    verdict: FinishVerdict | None = None


@dataclass
class AgentLoop:
    """The own engine (the default, the one production uses). `LangGraphLoop` (langgraph_loop.py) has the same fields
    and `run`, and shares `check_limits` and `act`: an engine owns only the control flow between them."""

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
            reason = self.check_limits(started)
            if reason:
                return LoopOutcome(reason, None, rejected, state.history)
            state.last = self.limits.last_step(state.steps)
            mark = self.mark()
            try:
                output = await model(state)
            except StopRun as s:
                return LoopOutcome(s.reason, None, rejected, state.history)
            state.steps += 1
            turn = await self.act(state.steps, state.last, output, mark, state.history)
            rejected.extend(turn.rejected)
            if turn.stopped_by:
                return LoopOutcome(turn.stopped_by, turn.verdict, rejected, state.history)

    # ── the parts every engine shares ──
    def check_limits(self, started: datetime) -> str | None:
        """Before a step: `timeout` or `budget` when a run limit is reached, else None."""
        return self.limits.stop_reason((self.clock() - started).total_seconds(), sum(self.tokens()))

    def mark(self) -> tuple[datetime, int, int]:
        """Time and tokens before a model step, so the step's record can say what it cost."""
        return (self.clock(), *self.tokens())

    async def act(
        self,
        step: int,
        last: bool,
        output: Any,
        mark: tuple[datetime, int, int],
        history: list[dict[str, Any]],
    ) -> Turn:
        """One model output: parse it, then feed an error back, run the finish hook, or run the pre-tool hooks and the
        tool. Appends this step's entry to `history` (when there is one) and its record to the trace."""

        def record(tool: str, args: Mapping[str, Any], outcome: str, result: Any) -> None:
            self._record(step, mark, tool, args, outcome, result)

        parsed = self.registry.parse(output)
        if isinstance(parsed, ToolError):
            result = parsed.result(self.registry.names)
            record(parsed.name or "-", {}, parsed.code, result)
            history.append({"step": step, "action": parsed.name, "result": result})
            return Turn(stopped_by="step_limit" if last else None)
        call: ToolCall = parsed
        if call.name == FINISH:
            verdict = await self.finish_hook.check(call.args)
            if verdict.rejected and not last:  # send the model back with the reasons
                result = verdict.feedback()
                record(FINISH, self.log_args(FINISH, call.args), "finish_rejected", result)
                # the model's own finish stays in the history (as data), so the item numbers in the result
                # refer to something it can see; each model step is a fresh request (review 2, finding 1)
                history.append({"step": step, "action": FINISH, **call.args, "result": result})
                return Turn(list(verdict.rejected))
            record(FINISH, self.log_args(FINISH, call.args), "ok", None)
            return Turn(list(verdict.rejected), "finished", verdict)
        if last:  # the last step must finish; anything else is not run
            record(call.name, self.log_args(call.name, call.args), "not_run", None)
            return Turn(stopped_by="step_limit")
        refused = next((e for h in self.pre_hooks if (e := h.before(call.name, call.args))), None)
        if refused:
            result = dict(refused) if isinstance(refused, Mapping) else {"error": refused}
        else:
            run = self.registry.get(call.name).run
            assert run is not None  # only FINISH has none
            result = await run(call.args)
        record(call.name, self.log_args(call.name, call.args), str(result.get("error", "ok")), result)
        history.append({"step": step, "action": call.name, **call.args, "result": result})
        return Turn()

    def _record(
        self, step: int, mark: tuple[datetime, int, int], tool: str, args: Mapping[str, Any], outcome: str, result: Any
    ) -> None:
        t0, in0, out0 = mark
        in1, out1 = self.tokens()
        ms = max(0, int((self.clock() - t0).total_seconds() * 1000))
        size = len(json.dumps(result, ensure_ascii=False)) if result is not None else 0
        self.trace.add(StepRecord(step, tool, args, outcome, size, in1 - in0, out1 - out0, ms))

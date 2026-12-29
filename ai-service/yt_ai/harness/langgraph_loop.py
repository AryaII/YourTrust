"""Harness part 1 once more, on LangGraph: the second engine of the comparison (`docs/deferred.md` row 43).

Not for production: `own` (`loop.AgentLoop`) is the default and the only engine the production image can run (this
module needs the optional extra `langgraph`, CI-D-019). It is imported only when `YT_AI_VERIFY_ENGINE=langgraph`
selects it (`engines.loop_class`), never at module import.

It replaces the *loop* only. The tools, the registry, the hooks, the limits, the context rules, the trace and the
`process` summary are the same objects; one turn's work after the model answered is the shared `AgentLoop.act`, the
limit check is the shared `AgentLoop.check_limits`. What this module owns is the control flow, as a graph:

    START -> guard --(limit reached)--> END
               |
             model --(StopRun)--> END
               |
              act  --(finished / step_limit)--> END
               |
             guard ...

The graph is compiled once per process; one run's objects (the loop, the model step, the start time) travel in the
run's `context`, its state (steps, history, rejections, the outcome) in the graph state. No checkpointer: a run
lives in memory, like the own engine's. LangSmith tracing is switched off when this module is imported and again for
every run, whatever `LANGSMITH_TRACING` or `LANGCHAIN_TRACING_V2` say: trace lines go to our logs only.
"""

from __future__ import annotations

import operator
from dataclasses import dataclass
from datetime import datetime
from typing import Annotated, Any, TypedDict

import langsmith
from langgraph.graph import END, START, StateGraph
from langgraph.runtime import Runtime

from .hooks import FinishVerdict, Rejected
from .loop import AgentLoop, LoopOutcome, LoopState, ModelStep
from .permissions import StopRun

langsmith.configure(enabled=False)  # process-wide; `run` also opens a disabled tracing context


class _State(TypedDict, total=False):
    steps: int
    last: bool
    output: Any
    mark: tuple[datetime, int, int]
    history: Annotated[list[dict[str, Any]], operator.add]  # each node returns only its new entries
    rejected: Annotated[list[Rejected], operator.add]
    stopped_by: str | None
    verdict: FinishVerdict | None


@dataclass(frozen=True)
class _Run:
    loop: AgentLoop
    model: ModelStep
    started: datetime


async def _guard(state: _State, runtime: Runtime[_Run]) -> dict[str, Any]:  # async: a sync node runs on a thread
    return {"stopped_by": runtime.context.loop.check_limits(runtime.context.started)}


async def _model(state: _State, runtime: Runtime[_Run]) -> dict[str, Any]:
    loop = runtime.context.loop
    steps = state["steps"]
    last = loop.limits.last_step(steps)
    mark = loop.mark()
    try:
        output = await runtime.context.model(LoopState(list(state["history"]), steps, last))
    except StopRun as s:
        return {"stopped_by": s.reason}
    return {"steps": steps + 1, "last": last, "output": output, "mark": mark}


async def _act(state: _State, runtime: Runtime[_Run]) -> dict[str, Any]:
    new: list[dict[str, Any]] = []
    turn = await runtime.context.loop.act(state["steps"], state["last"], state["output"], state["mark"], new)
    return {"history": new, "rejected": turn.rejected, "stopped_by": turn.stopped_by, "verdict": turn.verdict}


def _stop_or(next_node: str) -> Any:
    def route(state: _State) -> str:
        return END if state.get("stopped_by") else next_node

    return route


def _graph() -> Any:
    g = StateGraph(_State, context_schema=_Run)
    g.add_node("guard", _guard)
    g.add_node("model", _model)
    g.add_node("act", _act)
    g.add_edge(START, "guard")
    g.add_conditional_edges("guard", _stop_or("model"), ["model", END])
    g.add_conditional_edges("model", _stop_or("act"), ["act", END])
    g.add_conditional_edges("act", _stop_or("guard"), ["guard", END])
    return g.compile(name="verify_loop")


GRAPH = _graph()
SUPERSTEPS_PER_TURN = 3  # guard, model, act


@dataclass
class LangGraphLoop(AgentLoop):
    """The same fields and the same `run` as `AgentLoop`; only the control flow is LangGraph's."""

    async def run(self, model: ModelStep) -> LoopOutcome:
        start: _State = {"steps": 0, "last": False, "history": [], "rejected": [], "stopped_by": None, "verdict": None}
        # our own limits stop the run first; the recursion limit is only a backstop against a routing bug
        config: Any = {"recursion_limit": SUPERSTEPS_PER_TURN * (self.limits.max_steps + 1) + 1}
        with langsmith.tracing_context(enabled=False):
            end = await GRAPH.ainvoke(start, config, context=_Run(self, model, self.clock()))
        return LoopOutcome(end["stopped_by"], end.get("verdict"), list(end["rejected"]), list(end["history"]))

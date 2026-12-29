"""Which loop runs an agent: `own` (`loop.AgentLoop`, the default and the only one production uses) or `langgraph`
(`langgraph_loop.LangGraphLoop`, the comparison of `docs/deferred.md` row 43). `YT_AI_VERIFY_ENGINE` selects it.

LangGraph is imported here, on first selection, never at module import: without the optional extra `langgraph`
the service starts and runs `own` as before, and selecting `langgraph` is a clear error at start (`main.create_app`
calls `loop_class` once before it serves anything). Not cached here: after the first import it is a lookup in
`sys.modules`.
"""

from __future__ import annotations

from .loop import AgentLoop

ENGINES = ("own", "langgraph")


class EngineUnavailable(RuntimeError):
    pass


def loop_class(name: str) -> type[AgentLoop]:
    if name == "own":
        return AgentLoop
    if name == "langgraph":
        try:
            from .langgraph_loop import LangGraphLoop
        except ImportError as e:
            raise EngineUnavailable(
                "YT_AI_VERIFY_ENGINE=langgraph needs the optional extra: pip install -e '.[langgraph]' "
                f"(import failed: {e.name or 'langgraph'})"
            ) from None
        return LangGraphLoop
    raise EngineUnavailable(f"YT_AI_VERIFY_ENGINE must be one of {', '.join(ENGINES)}")

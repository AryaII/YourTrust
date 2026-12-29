"""The verifier's two loop engines (`docs/deferred.md` row 43, CI-D-019): `own` (default, production) and
`langgraph` (optional extra, comparison only). The parts' tests run on both through the fixture `engine`
(tests/test_harness.py, tests/test_verify.py, tests/test_verify_eval.py); these are the tests of the switch itself."""

from __future__ import annotations

import importlib
import logging
import os
import subprocess
import sys
from pathlib import Path
from typing import Any

import pytest

from yt_ai import config
from yt_ai.config import Settings
from yt_ai.harness.engines import EngineUnavailable, loop_class
from yt_ai.harness.loop import AgentLoop

from .conftest import SCHEMAS
from .engines import HAS_LANGGRAPH
from .test_verify import URL_A, Kit, act, finish, item

AI_SERVICE = Path(__file__).resolve().parents[1]
needs_langgraph = pytest.mark.skipif(not HAS_LANGGRAPH, reason="extra not installed")

# Starts the service the way main.py does, with every `langgraph*` and `langsmith*` import refused.
_WITHOUT_EXTRA = r"""
import asyncio, sys
from importlib.abc import MetaPathFinder

class Refuse(MetaPathFinder):
    def find_spec(self, name, path=None, target=None):
        if name.split(".")[0] in ("langgraph", "langsmith", "langchain_core"):
            raise ImportError(f"No module named {name!r}", name=name)
        return None

sys.meta_path.insert(0, Refuse())
from fastapi.testclient import TestClient
from yt_ai.config import Settings
from yt_ai.harness.engines import EngineUnavailable
from yt_ai.main import create_app
from yt_ai.providers import FakeProvider

schemas = sys.argv[1]
with TestClient(create_app(Settings(schema_dir=schemas, consumer_enabled=False), provider=FakeProvider())) as c:
    assert c.get("/healthz").json() == {"ok": True}
try:
    create_app(Settings(schema_dir=schemas, consumer_enabled=False, verify_engine="langgraph"), provider=FakeProvider())
except EngineUnavailable as e:
    print("refused:", e)
else:
    raise SystemExit("langgraph selected without the extra must not start")
assert not any(m.split(".")[0] in ("langgraph", "langsmith", "langchain_core") for m in sys.modules)
print("own ok")
"""


def test_fr_bt_11_engine_service_starts_without_the_extra_and_langgraph_is_a_start_error() -> None:
    env = {k: v for k, v in os.environ.items() if not k.startswith(("YT_", "LANGSMITH_", "LANGCHAIN_"))}
    out = subprocess.run(  # noqa: S603 (our own constant script, the test's interpreter)
        [sys.executable, "-I", "-c", _WITHOUT_EXTRA, str(SCHEMAS)],
        cwd=AI_SERVICE,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert out.returncode == 0, out.stderr[-2000:]
    assert "own ok" in out.stdout
    assert "refused: YT_AI_VERIFY_ENGINE=langgraph needs the optional extra" in out.stdout


def test_fr_bt_11_engine_own_run_without_the_extra(monkeypatch: pytest.MonkeyPatch) -> None:
    """In this process: with `langgraph` unimportable, `own` runs a whole verify task as before."""
    for name in [m for m in sys.modules if m.split(".")[0] == "langgraph" or m == "yt_ai.harness.langgraph_loop"]:
        monkeypatch.delitem(sys.modules, name)
    monkeypatch.setitem(sys.modules, "langgraph", None)  # `import langgraph` raises ImportError
    with pytest.raises(EngineUnavailable, match="optional extra"):
        loop_class("langgraph")
    kit = Kit([act(action="read_page", url=URL_A), finish(item())], verify_engine="own")
    assert kit.run().payload["status"] == "ok"


def test_fr_bt_11_engine_config() -> None:
    assert Settings(schema_dir=SCHEMAS).verify_engine == "own"
    assert config.load({"YT_AI_VERIFY_ENGINE": "langgraph"}).verify_engine == "langgraph"
    with pytest.raises(ValueError, match="YT_AI_VERIFY_ENGINE"):
        config.load({"YT_AI_VERIFY_ENGINE": "crewai"})
    assert loop_class("own") is AgentLoop
    with pytest.raises(EngineUnavailable):
        loop_class("crewai")
        loop_class("crewai")


def _comparable(payload: dict[str, Any]) -> dict[str, Any]:
    p = {k: v for k, v in payload.items() if k != "trace_id"}
    p["process"] = {k: v for k, v in payload["process"].items() if k != "duration_ms"}
    return p


@needs_langgraph
@pytest.mark.parametrize(
    "script",
    [
        [act(action="search", query="自来水 检测"), act(action="read_page", url=URL_A), finish(item())],
        [act(action="read_page", url=URL_A), finish(item(quote="不在页面上的一句话而已")), finish(item())],
        [act(action="nope"), act(action="search", query="x"), act(action="search", query="y")],
    ],
    ids=["grounded", "rejected-then-fixed", "step-limit"],
)
def test_fr_bt_11_engine_same_result_on_both(script: list[Any], caplog: pytest.LogCaptureFixture) -> None:
    """Nothing outside the verifier knows which engine ran: the same script gives the same event (but its trace id
    and its duration) and the same step log."""
    out = {}
    caplog.set_level(logging.INFO, logger="yt_ai.harness")
    for name in ("own", "langgraph"):
        caplog.clear()
        kit = Kit(list(script), verify_engine=name, verify_max_steps=3)
        payload = _comparable(kit.run().payload)
        steps = [
            (r.step, r.tool, r.tool_args, r.outcome, r.result_chars, r.tokens_in, r.tokens_out)  # type: ignore[attr-defined]
            for r in caplog.records
            if r.getMessage() == "agent step"
        ]
        out[name] = (payload, steps)
    assert out["own"][1] and out["own"] == out["langgraph"]


@needs_langgraph
def test_fr_bt_11_engine_langsmith_tracing_is_off_whatever_the_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    import langsmith.utils
    from langchain_core.tracers.context import _tracing_v2_is_enabled
    from langsmith._internal import _context

    monkeypatch.setenv("LANGSMITH_TRACING", "true")
    monkeypatch.setenv("LANGCHAIN_TRACING_V2", "true")
    monkeypatch.setenv("LANGSMITH_API_KEY", "lsv2-not-a-real-key")  # gitleaks:allow
    langsmith.utils.get_env_var.cache_clear()  # type: ignore[attr-defined]  # lru_cache over an overload
    monkeypatch.setattr(_context, "_GLOBAL_TRACING_ENABLED", None)
    reset = _context._TRACING_ENABLED.set(None)  # what an earlier `configure` left in this context
    try:
        assert langsmith.utils.tracing_is_enabled() is True  # the environment alone would switch it on
    finally:
        _context._TRACING_ENABLED.reset(reset)

    from yt_ai.harness import langgraph_loop

    importlib.reload(langgraph_loop)  # what a start with that environment does
    seen: list[tuple[Any, Any]] = []

    kit = Kit([act(action="read_page", url=URL_A), finish(item())], verify_engine="langgraph")
    real = kit.provider.complete

    async def complete(req: Any) -> Any:
        seen.append((langsmith.utils.tracing_is_enabled(), _tracing_v2_is_enabled()))
        return await real(req)

    monkeypatch.setattr(kit.provider, "complete", complete)
    posted: list[Any] = []
    monkeypatch.setattr(langsmith.Client, "create_run", lambda *a, **k: posted.append(a))
    try:
        assert kit.run().payload["status"] == "ok"
    finally:
        langsmith.utils.get_env_var.cache_clear()  # type: ignore[attr-defined]  # lru_cache over an overload
    assert seen and all(s == (False, False) for s in seen)
    assert langsmith.utils.tracing_is_enabled() is False and posted == []

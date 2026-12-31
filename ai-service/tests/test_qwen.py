"""QwenProvider over httpx (CI-O-011 (1)) and the check command (CI-O-011 (3)). Every answer is recorded:
`httpx.MockTransport`, never the vendor. The model name is an opaque string."""

from __future__ import annotations

import asyncio
import io
import json
import logging
import re
from collections.abc import Callable
from pathlib import Path
from typing import Any

import httpx
import pytest

from yt_ai import config, judge
from yt_ai.config import Settings
from yt_ai.content import FakeContentSource
from yt_ai.events import EventValidator
from yt_ai.jsonlog import JSONFormatter
from yt_ai.providers import (
    CompletionRequest,
    FakeProvider,
    ProviderError,
    ProviderRefused,
    QwenProvider,
    from_settings,
)
from yt_ai.providers.check import PROBE_MODEL, check, error_probe, shape
from yt_ai.providers.masking import MaskingProvider
from yt_ai.retry import deadline_passed, infrastructure_cause
from yt_ai.tasks import precheck, summary, verify

from .conftest import SCHEMAS
from .engine_kit import Msg, make_rig, precheck_task, raw, run_until, simple_input, ulid

KEY = "sk-test-not-a-real-key-0000"  # gitleaks:allow
BASE = "https://model.example.test/compatible-mode/v1"
MODEL = "model-under-test"
SECRET_TEXT = "页面里的秘密句子 13812345678"
REQ = CompletionRequest(
    task="precheck",
    instructions="Answer with one JSON object.",
    data={"submission": SECRET_TEXT, "n": 1},
    max_output_tokens=300,
    timeout_s=5.0,
)

Handler = Callable[[httpx.Request], httpx.Response]


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def ok_body(content: str | None, finish: str = "stop", **extra: Any) -> dict[str, Any]:
    return {
        "id": "chatcmpl-1",
        "model": "answer-model",
        "choices": [{"index": 0, "finish_reason": finish, "message": {"role": "assistant", "content": content}}],
        "usage": {"prompt_tokens": 120, "completion_tokens": 30, "total_tokens": 150},
        **extra,
    }


class Recorder:
    def __init__(self, handler: Handler) -> None:
        self.handler = handler
        self.requests: list[httpx.Request] = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        return self.handler(request)


def provider(handler: Handler) -> tuple[QwenProvider, Recorder]:
    rec = Recorder(handler)
    client = httpx.AsyncClient(transport=httpx.MockTransport(rec))
    return QwenProvider(MODEL, KEY, BASE + "/", client=client), rec


def complete(handler: Handler, req: CompletionRequest = REQ) -> Any:
    p, _ = provider(handler)

    async def go() -> Any:
        try:
            return await p.complete(req)
        finally:
            await p.aclose()

    return run(go())


def logs(caplog: pytest.LogCaptureFixture) -> str:
    f = JSONFormatter()
    return "\n".join(f.format(r) for r in caplog.records)


# ── request ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_request_body_snapshot() -> None:
    """The fields of the brief: data only in the user message, as one JSON string; thinking off; JSON object mode."""
    p, rec = provider(lambda _r: httpx.Response(200, json=ok_body('{"result": "pass", "reasons": []}')))
    run(p.complete(REQ))
    (r,) = rec.requests
    assert r.method == "POST" and str(r.url) == BASE + "/chat/completions"
    assert r.headers["authorization"] == "Bearer " + KEY
    assert r.headers["content-type"] == "application/json"
    body = json.loads(r.content)
    assert body == {
        "model": MODEL,
        "messages": [
            {"role": "system", "content": REQ.instructions},
            {"role": "user", "content": json.dumps(REQ.data, ensure_ascii=False)},
        ],
        "max_completion_tokens": 300,
        "temperature": 0,
        "stream": False,
        "response_format": {"type": "json_object"},
        "enable_thinking": False,
    }
    assert SECRET_TEXT not in body["messages"][0]["content"]
    assert "max_tokens" not in body and "tools" not in body


def test_timeout_comes_from_the_request() -> None:
    p, rec = provider(lambda _r: httpx.Response(200, json=ok_body("{}")))
    run(p.complete(REQ))
    assert rec.requests[0].extensions["timeout"]["read"] == REQ.timeout_s


def test_ready_needs_model_key_and_base_url() -> None:
    assert QwenProvider(MODEL, KEY, BASE).ready()
    for m, k, b in (("", KEY, BASE), (MODEL, "", BASE), (MODEL, KEY, "")):
        p = QwenProvider(m, k, b)
        assert not p.ready()
        with pytest.raises(ProviderError):
            run(p.complete(REQ))


def test_every_instruction_constant_says_json() -> None:
    """The vendor answers 400 to `json_object` mode when the prompt lacks the word JSON: losing it fails here."""
    consts = {
        "precheck": precheck.INSTRUCTIONS,
        "precheck repair": precheck.REPAIR_INSTRUCTIONS,
        "summary": summary.INSTRUCTIONS,
        "summary repair": summary.REPAIR_INSTRUCTIONS,
        "verify": verify.INSTRUCTIONS,
        "judge": judge.INSTRUCTIONS,
        "judge repair": judge.REPAIR_INSTRUCTIONS,
    }
    for name, text in consts.items():
        assert "JSON" in text, name


# ── answers ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_success_parses_the_object_and_counts_tokens() -> None:
    res = complete(lambda _r: httpx.Response(200, json=ok_body('{"result": "pass", "reasons": []}')))
    assert res.output == {"result": "pass", "reasons": []}
    assert (res.model, res.tokens_in, res.tokens_out) == ("answer-model", 120, 30)


def test_reasoning_content_is_ignored() -> None:
    body = ok_body('{"a": 1}')
    body["choices"][0]["message"]["reasoning_content"] = "thinking " + SECRET_TEXT
    assert complete(lambda _r: httpx.Response(200, json=body)).output == {"a": 1}


@pytest.mark.parametrize(
    ("content", "finish"),
    [
        ("this is not JSON", "stop"),
        ('["a list", "not an object"]', "stop"),
        ('{"a": 1} {"b": 2}', "stop"),
        ("", "length"),  # thinking or a long answer filled the limit
        ('{"a": 1}', "length"),  # cut: never trusted even when it parses
        ("   ", "stop"),
        (None, "stop"),
    ],
)
def test_unusable_text_is_empty_output_with_real_tokens(content: str | None, finish: str) -> None:
    """providers/base.py: not one JSON object -> output {} and real token counts (the repair path), not an error."""
    res = complete(lambda _r: httpx.Response(200, json=ok_body(content, finish)))
    assert res.output == {} and (res.tokens_in, res.tokens_out) == (120, 30)


def test_body_that_is_not_json_is_empty_output() -> None:
    res = complete(lambda _r: httpx.Response(200, text="<html>gateway</html>"))
    assert res.output == {} and (res.tokens_in, res.tokens_out) == (0, 0) and res.model == MODEL


# ── errors ──────────────────────────────────────────────────────────────────────────────────────────────────────────
# status, documented code, the class under yt_ai.retry.infrastructure_cause (rule 3's closed list: 502/503/504, and
# from the model provider also 429 and 500, CI-D-020 (1); a rejected request, key, access or model name counts).
STATUSES = [
    (400, "InvalidParameter", None),
    (401, "InvalidApiKey", None),
    (403, "AccessDenied", None),
    (404, "ModelNotFound", None),
    (429, "Throttling.RateQuota", "http_429"),
    (429, "Throttling.AllocationQuota", "http_429"),
    (429, "LimitRequests", "http_429"),
    (429, "insufficient_quota", "http_429"),
    (500, "InternalError", "http_500"),
    (500, "RequestTimeOut", "http_500"),
    (503, "ServiceUnavailable", "http_503"),
]


@pytest.mark.parametrize(("status", "code", "cause"), STATUSES)
def test_error_status_is_provider_error_with_status(status: int, code: str, cause: str | None) -> None:
    with pytest.raises(ProviderError) as e:
        complete(lambda _r: httpx.Response(status, json={"error": {"code": code, "message": "m", "type": "t"}}))
    assert not isinstance(e.value, ProviderRefused)
    assert e.value.status == status and e.value.code == code
    assert isinstance(e.value.__cause__, httpx.HTTPStatusError)
    assert infrastructure_cause(e.value) == cause


@pytest.mark.parametrize(
    "body",
    [
        {"error": {"code": "invalid_api_key", "message": "m", "type": "invalid_request_error"}},  # OpenAI-style
        {"code": "invalid_api_key", "message": "m", "request_id": "req-123"},  # DashScope-style, top level
    ],
)
def test_both_error_shapes_give_the_code(body: dict[str, Any], caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)
    with pytest.raises(ProviderError) as e:
        complete(lambda _r: httpx.Response(401, json=body))
    assert e.value.code == "invalid_api_key" and e.value.status == 401
    rec = next(r for r in caplog.records if r.getMessage() == "qwen call failed")
    assert rec.__dict__["error_code"] == "invalid_api_key" and rec.__dict__["status"] == 401
    if "request_id" in body:
        assert rec.__dict__["request_id"] == "req-123"


def test_request_id_from_a_header(caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)

    def handler(_r: httpx.Request) -> httpx.Response:
        return httpx.Response(500, json={"error": {"code": "internal_error"}}, headers={"x-request-id": "abc-1"})

    with pytest.raises(ProviderError):
        complete(handler)
    rec = next(r for r in caplog.records if r.getMessage() == "qwen call failed")
    assert rec.__dict__["request_id"] == "abc-1" and rec.__dict__["error_code"] == "internal_error"


def test_error_body_not_json_has_no_code() -> None:
    with pytest.raises(ProviderError) as e:
        complete(lambda _r: httpx.Response(502, text="Bad Gateway"))
    assert e.value.status == 502 and e.value.code == ""
    assert infrastructure_cause(e.value) == "http_502"


def test_free_text_in_the_code_field_is_not_kept(caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)
    with pytest.raises(ProviderError) as e:
        complete(lambda _r: httpx.Response(400, json={"code": SECRET_TEXT, "message": SECRET_TEXT}))
    assert e.value.code == "" and SECRET_TEXT not in logs(caplog) and SECRET_TEXT not in str(e.value)


@pytest.mark.parametrize("status", [400, 403])
@pytest.mark.parametrize("code", ["DataInspectionFailed", "data_inspection_failed"])
@pytest.mark.parametrize("nested", [True, False])
def test_data_inspection_is_refused(status: int, code: str, nested: bool) -> None:
    body: dict[str, Any] = {"error": {"code": code, "message": "m"}} if nested else {"code": code, "message": "m"}
    with pytest.raises(ProviderRefused) as e:
        complete(lambda _r: httpx.Response(status, json=body))
    assert e.value.status == status and e.value.code == code
    assert infrastructure_cause(e.value) is None


def test_connect_timeout_is_an_outage() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        raise httpx.ConnectTimeout("connect", request=r)

    with pytest.raises(ProviderError) as e:
        complete(handler)
    assert e.value.status is None and isinstance(e.value.__cause__, httpx.ConnectTimeout)
    assert infrastructure_cause(e.value) == "connect_timeout" and not deadline_passed(e.value)


def test_read_timeout_counts() -> None:
    """The request was sent: CI-D-006 (3), it counts and is a deadline, not an outage."""

    def handler(r: httpx.Request) -> httpx.Response:
        raise httpx.ReadTimeout("read", request=r)

    with pytest.raises(ProviderError) as e:
        complete(handler)
    assert isinstance(e.value.__cause__, httpx.ReadTimeout)
    assert infrastructure_cause(e.value) is None and deadline_passed(e.value)


def test_connection_refused_is_an_outage() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused", request=r)

    with pytest.raises(ProviderError) as e:
        complete(handler)
    assert infrastructure_cause(e.value) == "connection_refused"


@pytest.mark.parametrize(
    "handler",
    [
        lambda _r: httpx.Response(200, json=ok_body(json.dumps({"echo": SECRET_TEXT}, ensure_ascii=False))),
        lambda _r: httpx.Response(401, json={"error": {"code": "invalid_api_key", "message": KEY + SECRET_TEXT}}),
        lambda _r: httpx.Response(200, json=ok_body("not json " + SECRET_TEXT)),
        lambda r: (_ for _ in ()).throw(httpx.ReadTimeout("read " + KEY, request=r)),
    ],
)
def test_key_and_text_appear_in_no_log_line_and_no_exception_text(
    handler: Handler, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    try:
        complete(handler)
    except ProviderError as e:
        assert KEY not in str(e) and SECRET_TEXT not in str(e)
    out = logs(caplog)
    assert KEY not in out and SECRET_TEXT not in out and "13812345678" not in out


def test_one_shared_client_closed_by_aclose() -> None:
    calls: list[int] = []

    def handler(_r: httpx.Request) -> httpx.Response:
        calls.append(1)
        return httpx.Response(200, json=ok_body("{}"))

    p, _ = provider(handler)

    async def go() -> None:
        await p.complete(REQ)
        first = p._http()
        await p.complete(REQ)
        assert p._http() is first
        await p.aclose()
        assert first.is_closed

    run(go())
    assert len(calls) == 2


def test_masking_provider_sends_masked_data() -> None:
    p, rec = provider(lambda _r: httpx.Response(200, json=ok_body("{}")))
    run(MaskingProvider(p).complete(REQ))
    sent = json.loads(rec.requests[0].content)["messages"][1]["content"]
    assert "13812345678" not in sent and "[手机号]" in sent


# ── check command ───────────────────────────────────────────────────────────────────────────────────────────────────
def settings(**kw: Any) -> Settings:
    base: dict[str, Any] = {"provider": "qwen", "model": MODEL, "qwen_api_key": KEY, "qwen_base_url": BASE}
    return Settings(**{**base, **kw})


def run_check(handler: Handler, s: Settings | None = None, probe: bool = False) -> tuple[int, str, Recorder]:
    rec = Recorder(handler)
    out = io.StringIO()
    t = httpx.MockTransport(rec)
    ticks = iter([10.0, 10.25])
    s = s or settings()
    code = run(error_probe(s, out, t) if probe else check(s, out, t, clock=lambda: next(ticks)))
    return code, out.getvalue(), rec


def lines(text: str) -> dict[str, str]:
    return dict(line.split(": ", 1) for line in text.splitlines())


def test_check_success_prints_the_facts_and_exits_0() -> None:
    code, out, rec = run_check(lambda _r: httpx.Response(200, json=ok_body('{"ok": true}')))
    assert code == 0 and len(rec.requests) == 1
    assert lines(out) == {
        "provider": "qwen",
        "model": MODEL,
        "model.precheck": f"{MODEL} (YT_AI_MODEL)",
        "model.summary": f"{MODEL} (YT_AI_MODEL)",
        "model.judge_same_claim": f"{MODEL} (YT_AI_MODEL)",
        "model.verify": f"{MODEL} (YT_AI_MODEL)",
        "base_url_host": "model.example.test",
        "latency_ms": "250",
        "http_status": "200",
        "answer_model": "answer-model",
        "tokens_in": "120",
        "tokens_out": "30",
        "finish_reason": "stop",
        "output_parsed": "True",
    }
    assert KEY not in out and '{"ok": true}' not in out and "ping" not in out


def test_check_unparsed_output_exits_1() -> None:
    code, out, _ = run_check(lambda _r: httpx.Response(200, json=ok_body("", "length")))
    assert code == 1 and lines(out)["output_parsed"] == "False" and lines(out)["finish_reason"] == "length"


def test_check_error_prints_status_and_code_only() -> None:
    body = {"error": {"code": "InvalidApiKey", "message": "Invalid API-key provided: " + KEY}}
    code, out, _ = run_check(lambda _r: httpx.Response(401, json=body))
    assert code == 1
    got = lines(out)
    assert got["http_status"] == "401" and got["error_code"] == "InvalidApiKey"
    assert KEY not in out and "Invalid API-key" not in out


def test_check_not_configured_makes_no_call() -> None:
    code, out, rec = run_check(lambda _r: httpx.Response(200), settings(qwen_api_key=""))
    assert code == 1 and rec.requests == [] and "not configured" in out


def test_error_probe_prints_only_the_shape() -> None:
    body: dict[str, Any] = {
        "error": {"code": "model_not_found", "message": "The model " + PROBE_MODEL + " does not exist", "n": 1}
    }
    body["request_id"] = "rid-secret-value"

    def handler(r: httpx.Request) -> httpx.Response:
        assert json.loads(r.content)["model"] == PROBE_MODEL
        return httpx.Response(404, json=body, headers={"x-request-id": "hdr-secret-value"})

    code, out, _ = run_check(handler, probe=True)
    assert code == 0
    got = lines(out)
    assert got["http_status"] == "404"
    assert got["body_shape"] == str({"error": {"code": "str", "message": "str", "n": "int"}, "request_id": "str"})
    assert "x-request-id" in got["header_names"]
    for value in ("model_not_found", "does not exist", "rid-secret-value", "hdr-secret-value", KEY):
        assert value not in out


def test_error_probe_body_not_json() -> None:
    code, out, _ = run_check(lambda _r: httpx.Response(404, text="nope"), probe=True)
    assert code == 1 and lines(out)["body_shape"] == "(not JSON)"


def test_shape_hides_values() -> None:
    assert shape({"a": [{"b": None, "c": True}], "d": 1.5}) == {"a": [{"b": "null", "c": "bool"}], "d": "float"}


# ── the engine: a refused input ends the task at once ───────────────────────────────────────────────────────────────
class Refusing(FakeProvider):
    async def complete(self, req: CompletionRequest) -> Any:
        self.calls.append(req)
        raise ProviderRefused("refused", status=400, code="DataInspectionFailed")


def test_refused_input_is_input_refused_without_retry_or_dlq() -> None:
    """A retry gets the same refusal: one call, `ai.task_failed` INPUT_REFUSED retryable=false, no dead letter, so Go
    sends the pre-check to manual review (B9b, E54) at once."""
    provider = Refusing()
    rig = make_rig(
        handlers={"ai.precheck_requested": precheck.handle_precheck},
        provider=provider,
        content=FakeContentSource(prechecks={ulid(1): simple_input("要求", "提交")}),
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), offset=0))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"]["error_code"] == "INPUT_REFUSED" and ev["payload"]["retryable"] is False
    assert len(provider.calls) == 1 and rig.dlq() == [] and rig.sleep.delays == []
    assert EventValidator(SCHEMAS).errors(ev) == []


# ── a model per task (CI-D-020 (3)) ─────────────────────────────────────────────────────────────────────────────────
TASK_MODELS = {"precheck": "model-precheck", "summary": "model-summary", "judge_same_claim": "", "verify": "model-v"}


def sent_model(task: str, answer: dict[str, Any] | None = None) -> tuple[str, Any]:
    rec = Recorder(lambda _r: httpx.Response(200, json=answer or ok_body("{}")))
    client = httpx.AsyncClient(transport=httpx.MockTransport(rec))
    p = QwenProvider(MODEL, KEY, BASE, task_models=TASK_MODELS, client=client)

    async def go() -> Any:
        try:
            return await p.complete(CompletionRequest(task=task, instructions="JSON", data={}))
        finally:
            await p.aclose()

    res = run(go())
    return json.loads(rec.requests[0].content)["model"], res


@pytest.mark.parametrize(
    ("task", "model"),
    [
        ("precheck", "model-precheck"),
        ("summary", "model-summary"),
        ("verify", "model-v"),
        ("judge_same_claim", MODEL),  # its variable is empty: YT_AI_MODEL
        ("check", MODEL),  # no variable of its own
        ("unknown", MODEL),
    ],
)
def test_ci_d_020_model_per_task_is_picked_by_the_request_task(task: str, model: str) -> None:
    assert sent_model(task)[0] == model


def test_ci_d_020_result_carries_the_model_that_answered() -> None:
    """The answer's `model` when it names one; else the model we sent, never YT_AI_MODEL for an overridden task."""
    assert sent_model("precheck")[1].model == "answer-model"
    without = ok_body("{}")
    del without["model"]
    assert sent_model("precheck", without)[1].model == "model-precheck"
    assert sent_model("judge_same_claim", without)[1].model == MODEL


def test_ci_d_020_ready_looks_at_yt_ai_model_only() -> None:
    every = {t: "m-" + t for t in config.TASK_MODEL_VARS}
    assert not QwenProvider("", KEY, BASE, task_models=every).ready()
    assert QwenProvider(MODEL, KEY, BASE).ready()


def test_ci_d_020_settings_from_variables_and_fallback() -> None:
    variables = {
        "YT_AI_MODEL": "base",
        "YT_AI_MODEL_PRECHECK": " pre ",
        "YT_AI_MODEL_SUMMARY": "",
        "YT_AI_MODEL_JUDGE": "judge",
        "YT_AI_MODEL_VERIFY": "ver",
    }
    s = config.load(variables)
    assert s.task_models() == {"precheck": "pre", "judge_same_claim": "judge", "verify": "ver"}
    tasks = ("precheck", "summary", "judge_same_claim", "verify", "check")
    assert [s.model_for(t) for t in tasks] == ["pre", "base", "judge", "ver", "base"]
    assert config.load({"YT_AI_MODEL": "base"}).task_models() == {}


def test_ci_d_020_every_task_name_has_a_model_variable() -> None:
    """The keys of TASK_MODEL_VARS are the `CompletionRequest.task` strings the code sends: renaming a task without the
    table would silently send YT_AI_MODEL. `check` is the owner's command and has none."""
    src = Path(config.__file__).parent
    sent = {m for f in src.rglob("*.py") for m in re.findall(r'\btask="(\w+)"', f.read_text(encoding="utf-8"))}
    sent.add(judge.TASK)
    assert sent - {"check"} == set(config.TASK_MODEL_VARS)
    every = Settings(model="b", model_precheck="1", model_summary="2", model_judge="3", model_verify="4")
    assert set(every.task_models()) == set(config.TASK_MODEL_VARS)


def test_ci_d_020_from_settings_passes_the_task_models() -> None:
    p = from_settings(settings(model_verify="model-v"))
    assert isinstance(p, MaskingProvider) and isinstance(p.inner, QwenProvider)
    assert p.inner.model_for("verify") == "model-v" and p.inner.model_for("precheck") == MODEL


def test_ci_d_020_check_prints_the_model_of_each_task() -> None:
    _code, out, rec = run_check(
        lambda _r: httpx.Response(200, json=ok_body('{"ok": true}')), settings(model_precheck="model-precheck")
    )
    got = lines(out)
    assert got["model.precheck"] == "model-precheck (YT_AI_MODEL_PRECHECK)"
    assert got["model.summary"] == f"{MODEL} (YT_AI_MODEL)"
    assert got["model.judge_same_claim"] == f"{MODEL} (YT_AI_MODEL)"
    assert got["model.verify"] == f"{MODEL} (YT_AI_MODEL)"
    assert json.loads(rec.requests[0].content)["model"] == MODEL  # the check call itself uses YT_AI_MODEL


class ViaQwen(FakeProvider):
    def __init__(self, inner: QwenProvider) -> None:
        super().__init__()
        self.inner = inner

    async def complete(self, req: CompletionRequest) -> Any:
        self.calls.append(req)
        return await self.inner.complete(req)


@pytest.mark.parametrize("answer_names_model", [True, False])
def test_ci_d_020_precheck_event_carries_the_model_that_answered(answer_names_model: bool) -> None:
    body = ok_body('{"result": "pass", "reasons": []}')
    if not answer_names_model:
        del body["model"]
    rec = Recorder(lambda _r: httpx.Response(200, json=body))
    client = httpx.AsyncClient(transport=httpx.MockTransport(rec))
    s = settings(model_precheck="model-precheck")
    qwen = QwenProvider(s.model, KEY, BASE, task_models=s.task_models(), client=client)
    rig = make_rig(
        handlers={"ai.precheck_requested": precheck.handle_precheck},
        provider=ViaQwen(qwen),
        content=FakeContentSource(prechecks={ulid(1): simple_input("要求", "提交")}),
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), offset=0))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed", ev["payload"]
    assert json.loads(rec.requests[0].content)["model"] == "model-precheck"
    assert ev["payload"]["model"] == ("answer-model" if answer_names_model else "model-precheck")
    assert EventValidator(SCHEMAS).errors(ev) == []

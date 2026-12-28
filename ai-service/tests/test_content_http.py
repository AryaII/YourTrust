"""FR-BT-5 and FR-PL-3: the real content source against the internal API contract (api/internal.openapi.yaml).

No test needs the Go server. A local stub HTTP server (127.0.0.1, a random port) follows the YAML: it serves only the
paths the file declares, checks the path and query parameters against their patterns and the `X-Internal-Token`
header, and every answer it sends is validated against the response schema the file gives for that status. A test
that needs a broken server (not JSON, a schema violation, a redirect) says so with `raw=True` and the stub skips the
check for that one answer.

The client's runtime schemas are copies of the YAML schemas (no YAML parser at run time); the first tests fail if a
copy drifts from the file. The YAML is read with tests/yaml_subset.py (PyYAML is not a dependency, CI-D-003).
"""

from __future__ import annotations

import asyncio
import json
import logging
import re
import socket
import threading
import time
from collections.abc import Iterator
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
from jsonschema import Draft202012Validator

from yt_ai.config import Settings
from yt_ai.content import (
    ContentChanged,
    ContentUnavailable,
    EvidenceItem,
    PrecheckInput,
    PrecheckItem,
    PreviousItem,
    VerifyInput,
)
from yt_ai.content_http import (
    EVIDENCE_SNAPSHOT_SCHEMA,
    PRECHECK_INPUT_SCHEMA,
    TIMEOUT_S,
    TOKEN_HEADER,
    VERIFY_INPUT_SCHEMA,
    VERIFY_PATH,
    HttpContentSource,
)
from yt_ai.events import EventValidator
from yt_ai.jsonlog import JSONFormatter
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Reply
from yt_ai.retry import infrastructure_cause
from yt_ai.tasks.precheck import handle_precheck
from yt_ai.tasks.summary import handle_summary

from .conftest import ROOT
from .engine_kit import DLQ, PASS, Msg, distinct_precheck_task, make_rig, raw, run_until, ulid
from .yaml_subset import load as load_yaml

CONTRACT = load_yaml((ROOT / "api" / "internal.openapi.yaml").read_text("utf-8"))
TOKEN = "stub-internal-token-0001"  # gitleaks:allow
EMPTY_HASH = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"  # SHA-256 of ""
HASH = "ab" * 32
BOUNTY, SUBMISSION, CLAIM = ulid(1001), ulid(2001), ulid(4001)
SECRET_TEXT = "UNTRUSTED-BODY-TEXT-7Q"  # must never reach a log line or an exception message


# ── the contract, loaded from the YAML ──────────────────────────────────────────────────────────────────────────────
def _resolve(node: Any) -> Any:
    """Inline every local `$ref` of the contract (it has no cycles)."""
    if isinstance(node, dict):
        if set(node) == {"$ref"}:
            target: Any = CONTRACT
            for part in node["$ref"].removeprefix("#/").split("/"):
                target = target[part]
            return _resolve(target)
        return {k: _resolve(v) for k, v in node.items()}
    if isinstance(node, list):
        return [_resolve(v) for v in node]
    return node


def _without_descriptions(node: Any) -> Any:
    if isinstance(node, dict):
        return {k: _without_descriptions(v) for k, v in node.items() if k not in ("description", "summary")}
    if isinstance(node, list):
        return [_without_descriptions(v) for v in node]
    return node


def contract_schema(name: str) -> dict[str, Any]:
    schema: dict[str, Any] = _without_descriptions(_resolve(CONTRACT["components"]["schemas"][name]))
    return schema


def response_validator(path: str, status: int) -> Draft202012Validator:
    resp = _resolve(CONTRACT["paths"][path]["get"]["responses"][str(status)])
    schema = resp["content"]["application/json"]["schema"]
    Draft202012Validator.check_schema(schema)
    return Draft202012Validator(schema)


PRECHECK_PATH = "/internal/ai/precheck-input/{submission_id}"
EVIDENCE_PATH = "/internal/ai/evidence/{claim_id}"


def test_fr_bt_5_runtime_precheck_schema_equals_the_contract() -> None:
    assert PRECHECK_INPUT_SCHEMA == contract_schema("PrecheckInput")


def test_fr_pl_3_runtime_evidence_schema_equals_the_contract() -> None:
    assert EVIDENCE_SNAPSHOT_SCHEMA == contract_schema("EvidenceSnapshot")


def test_fr_bt_11_runtime_verify_input_schema_equals_the_contract() -> None:
    assert VERIFY_INPUT_SCHEMA == contract_schema("VerifyInput")


def test_fr_bt_5_client_settings_follow_the_contract() -> None:
    assert set(CONTRACT["paths"]) == {PRECHECK_PATH, EVIDENCE_PATH, VERIFY_PATH}
    assert all(set(op) == {"get"} for op in CONTRACT["paths"].values())  # read-only
    scheme = CONTRACT["components"]["securitySchemes"]["internalToken"]
    assert (scheme["type"], scheme["in"], scheme["name"]) == ("apiKey", "header", TOKEN_HEADER)
    assert Settings().content_base_url == CONTRACT["servers"][0]["url"]
    assert TIMEOUT_S == 5.0 and "timeout 5 s" in CONTRACT["info"]["description"]
    # The engine's own guard around a read must be longer than the client's timeout, so the client decides.
    assert TIMEOUT_S < Settings().call_timeout_s


def test_fr_bt_5_yaml_subset_loader_refuses_what_it_does_not_know() -> None:
    from .yaml_subset import YamlSubsetError

    for bad in ("a: &x 1\n", "a: *x\n", "a: !!str 1\n", "---\na: 1\n", "a: {b: 1,\n  c: 2}\n", "a: 1\na: 2\n"):
        with pytest.raises(YamlSubsetError):
            load_yaml(bad)
    assert load_yaml('a:\n  - b: "x#y" # c\n    d: [1, null, true]\n  - e\ng: >\n  h\n  i\n') == {
        "a": [{"b": "x#y", "d": [1, None, True]}, "e"],
        "g": "h i\n",
    }


# ── the stub server ─────────────────────────────────────────────────────────────────────────────────────────────────
@dataclass
class Answer:
    status: int
    body: Any = None
    raw: bool = False  # True: a deliberately broken answer; skip the contract check
    delay_s: float = 0.0
    headers: dict[str, str] = field(default_factory=dict)


@dataclass
class Stub:
    base_url: str
    token: str = TOKEN
    prechecks: dict[str, dict[str, Any]] = field(default_factory=dict)  # submission_id -> PrecheckInput
    evidence: dict[str, dict[str, Any]] = field(default_factory=dict)  # claim_id -> EvidenceSnapshot
    verifies: dict[str, dict[str, Any]] = field(default_factory=dict)  # bounty_id -> VerifyInput
    forced: list[Answer] = field(default_factory=list)  # answered first, in order, for any valid request
    requests: list[dict[str, Any]] = field(default_factory=list)
    checked: list[tuple[str, int]] = field(default_factory=list)  # (contract path, status) of validated answers
    contract_errors: list[str] = field(default_factory=list)  # answers that broke the contract (a test bug)

    def answer(self, path: str, query: dict[str, list[str]], headers: dict[str, str]) -> tuple[str | None, Answer]:
        self.requests.append({"path": path, "query": query, "headers": headers})
        tmpl, params = _match(path)
        if tmpl is None:
            return None, Answer(404, b"not a contract path", raw=True)  # outside the contract; Go's router 404s
        err = _check_params(tmpl, params, query)
        if err:
            return tmpl, Answer(400, {"code": "VALIDATION_FAILED", "message": err})
        if headers.get(TOKEN_HEADER.lower()) != self.token:
            return tmpl, Answer(401, {"code": "UNAUTHORIZED", "message": "missing or wrong token"})
        if self.forced:
            return tmpl, self.forced.pop(0)
        if tmpl == PRECHECK_PATH:
            body = self.prechecks.get(params["submission_id"])
            if body is None:
                return tmpl, Answer(404, {"code": "NOT_FOUND", "message": "unknown submission"})
            return tmpl, Answer(200, body)
        if tmpl == VERIFY_PATH:
            body = self.verifies.get(params["bounty_id"])
            if body is None:
                return tmpl, Answer(404, {"code": "NOT_FOUND", "message": "unknown bounty"})
            return tmpl, Answer(200, body)
        snap = self.evidence.get(params["claim_id"])
        if snap is None:
            return tmpl, Answer(404, {"code": "NOT_FOUND", "message": "unknown claim"})
        if snap["evidence_hash"] != query["evidence_hash"][0]:
            return tmpl, Answer(409, {"code": "CONTENT_CHANGED", "message": "evidence changed"})
        return tmpl, Answer(200, snap)


def _match(path: str) -> tuple[str | None, dict[str, str]]:
    for tmpl in CONTRACT["paths"]:
        rx = "^" + re.sub(r"\\{(\w+)\\}", r"(?P<\1>[^/]+)", re.escape(tmpl)) + "$"
        m = re.match(rx, path)
        if m:
            return tmpl, m.groupdict()
    return None, {}


def _check_params(tmpl: str, path_params: dict[str, str], query: dict[str, list[str]]) -> str:
    for p in _resolve(CONTRACT["paths"][tmpl]["get"]["parameters"]):
        values = [path_params[p["name"]]] if p["in"] == "path" else query.get(p["name"], [])
        if p.get("required") and not values:
            return f"missing {p['name']}"
        for v in values:
            if not re.match(p["schema"]["pattern"], v):
                return f"bad {p['name']}"
    return ""


def _handler(stub: Stub) -> type[BaseHTTPRequestHandler]:
    class H(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            u = urlsplit(self.path)
            headers = {k.lower(): v for k, v in self.headers.items()}
            tmpl, ans = stub.answer(u.path, parse_qs(u.query), headers)
            if ans.delay_s:
                time.sleep(ans.delay_s)
            if not ans.raw:
                assert tmpl is not None
                errors = list(response_validator(tmpl, ans.status).iter_errors(ans.body))
                if errors:  # an assert here would die in the server thread; the fixture fails the test instead
                    stub.contract_errors.append(f"{tmpl} {ans.status}: {[e.message for e in errors]}")
                else:
                    stub.checked.append((tmpl, ans.status))
            data = ans.body if isinstance(ans.body, bytes) else json.dumps(ans.body).encode()
            try:
                self.send_response(ans.status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                for k, v in ans.headers.items():
                    self.send_header(k, v)
                self.end_headers()
                self.wfile.write(data)
            except (BrokenPipeError, ConnectionResetError):
                pass  # the client gave up (timeout test)

        def log_message(self, format: str, *args: Any) -> None:
            pass

    return H


@pytest.fixture
def stub() -> Iterator[Stub]:
    s = Stub(base_url="")
    server = ThreadingHTTPServer(("127.0.0.1", 0), _handler(s))
    server.daemon_threads = True
    s.base_url = f"http://127.0.0.1:{server.server_address[1]}"
    t = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
    t.start()
    yield s
    server.shutdown()
    server.server_close()
    assert s.contract_errors == [], "the stub sent an answer that breaks api/internal.openapi.yaml"


def precheck_body(**over: Any) -> dict[str, Any]:
    body: dict[str, Any] = {
        "bounty_id": BOUNTY,
        "submission_id": SUBMISSION,
        "seq": 2,
        "requirements": "提供 2 个可靠来源，说明发布时间和原始出处。",
        "note": f"补充说明 {SECRET_TEXT}",
        "items": [
            {
                "stance": "support",
                "body": f"官网通告 {SECRET_TEXT}",
                "source_url": "https://example.gov/n",
                "material_count": 2,
            },
            {"stance": "refute", "body": "转载文章改动了数字。", "source_url": None, "material_count": 0},
        ],
    }
    body.update(over)
    return body


def snapshot(items: list[dict[str, Any]] | None = None, h: str = HASH) -> dict[str, Any]:
    if items is None:
        items = [
            {"evidence_id": ulid(3001), "stance": "support", "body": f"证据一 {SECRET_TEXT}", "source_url": None},
            {"evidence_id": ulid(3002), "stance": "refute", "body": "证据二。"},
        ]
    return {"claim_id": CLAIM, "evidence_hash": h, "items": items}


def verify_body(**over: Any) -> dict[str, Any]:
    body: dict[str, Any] = {
        "bounty_id": BOUNTY,
        "claim_id": CLAIM,
        "claim_title": f"某市自来水含有致癌物 {SECRET_TEXT}",
        "claim_text": None,
        "requirements": "提供 2 个可靠来源，说明发布时间和原始出处。",
        "evidence_hash": HASH,
        "previous_items": [],
    }
    body.update(over)
    return body


async def _with_source[T](stub: Stub, fn: Any, timeout_s: float = TIMEOUT_S, token: str = TOKEN) -> T:
    async with httpx.AsyncClient(trust_env=False) as client:
        src = HttpContentSource(stub.base_url, token, client, timeout_s=timeout_s)
        result: T = await fn(src)
        return result


def read_precheck(stub: Stub, **kw: Any) -> PrecheckInput:
    return asyncio.run(_with_source(stub, lambda s: s.precheck_input(BOUNTY, SUBMISSION), **kw))


def read_evidence(stub: Stub, h: str = HASH, **kw: Any) -> list[EvidenceItem]:
    return asyncio.run(_with_source(stub, lambda s: s.evidence(CLAIM, h), **kw))


def read_verify(stub: Stub, bounty_id: str = BOUNTY, **kw: Any) -> VerifyInput:
    return asyncio.run(_with_source(stub, lambda s: s.verify_input(bounty_id), **kw))


# ── 200 ─────────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_precheck_input_read_from_the_internal_api(stub: Stub) -> None:
    stub.prechecks[SUBMISSION] = precheck_body()
    inp = read_precheck(stub)

    assert inp == PrecheckInput(
        bounty_id=BOUNTY,
        submission_id=SUBMISSION,
        seq=2,
        requirements="提供 2 个可靠来源，说明发布时间和原始出处。",
        note=f"补充说明 {SECRET_TEXT}",
        items=(
            PrecheckItem("support", f"官网通告 {SECRET_TEXT}", "https://example.gov/n", 2),
            PrecheckItem("refute", "转载文章改动了数字。", None, 0),
        ),
    )
    (req,) = stub.requests
    assert req["path"] == f"/internal/ai/precheck-input/{SUBMISSION}" and req["query"] == {}
    assert req["headers"][TOKEN_HEADER.lower()] == TOKEN
    assert stub.checked == [(PRECHECK_PATH, 200)]


def test_fr_bt_5_precheck_input_without_optional_fields(stub: Stub) -> None:
    body = precheck_body(items=[{"stance": "support", "body": "只有正文。", "material_count": 0}])
    del body["note"]
    stub.prechecks[SUBMISSION] = body
    inp = read_precheck(stub)
    assert inp.note is None and inp.items == (PrecheckItem("support", "只有正文。", None, 0),)


def test_fr_pl_3_evidence_read_by_hash_from_the_internal_api(stub: Stub) -> None:
    stub.evidence[CLAIM] = snapshot()
    items = read_evidence(stub)

    assert items == [
        EvidenceItem(ulid(3001), "support", f"证据一 {SECRET_TEXT}"),
        EvidenceItem(ulid(3002), "refute", "证据二。"),
    ]
    (req,) = stub.requests
    assert req["path"] == f"/internal/ai/evidence/{CLAIM}"
    assert req["query"] == {"evidence_hash": [HASH]}  # echoed, never computed here
    assert stub.checked == [(EVIDENCE_PATH, 200)]


def test_fr_pl_3_evidence_empty_snapshot_is_an_empty_list(stub: Stub) -> None:
    stub.evidence[CLAIM] = snapshot([], EMPTY_HASH)
    assert read_evidence(stub, EMPTY_HASH) == []


# ── 404 and 409: permanent ──────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_precheck_unknown_submission_404_is_content_changed(stub: Stub) -> None:
    with pytest.raises(ContentChanged):
        read_precheck(stub)
    assert stub.checked == [(PRECHECK_PATH, 404)]


def test_fr_pl_3_evidence_unknown_claim_404_is_content_changed(stub: Stub) -> None:
    with pytest.raises(ContentChanged):
        read_evidence(stub)
    assert stub.checked == [(EVIDENCE_PATH, 404)]


def test_fr_pl_3_evidence_hash_mismatch_409_is_content_changed(stub: Stub) -> None:
    stub.evidence[CLAIM] = snapshot(h="cd" * 32)
    with pytest.raises(ContentChanged):
        read_evidence(stub)
    assert stub.checked == [(EVIDENCE_PATH, 409)]


# ── transient: 5xx, timeout, connection error ───────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize("status", [500, 502, 503, 504])
def test_fr_bt_5_server_error_is_content_unavailable(stub: Stub, status: int) -> None:
    stub.forced.append(Answer(status, b"upstream down", raw=True))
    with pytest.raises(ContentUnavailable):
        read_precheck(stub)
    stub.forced.append(Answer(status, b"upstream down", raw=True))
    with pytest.raises(ContentUnavailable):
        read_evidence(stub)


@pytest.mark.parametrize(
    "error_body",
    [
        {"code": "INTERNAL", "message": "db down"},  # InternalError, `INTERNAL` added to the enum (CI-B-012 (1))
        {"code": "INTERNAL", "message": "服务器内部错误", "request_id": "r-1"},  # the public `Error` object
        {"error": {"code": "INTERNAL"}},  # any other shape: the client does not parse a 5xx body
    ],
)
def test_fr_bt_5_server_error_body_is_not_parsed(stub: Stub, error_body: dict[str, Any]) -> None:
    """CI-D-003: a 5xx body may be the public `Error` object instead of `InternalError`; either way it is transient."""
    stub.prechecks[SUBMISSION] = precheck_body()
    for read in (read_precheck, read_evidence):
        stub.forced.append(Answer(500, error_body, raw=True))
        with pytest.raises(ContentUnavailable, match="http 500"):
            read(stub)


def test_fr_bt_5_internal_error_enum_has_internal() -> None:
    """The contract's `InternalError.code` now lists `INTERNAL` (CI-B-012 (1)); the stub may answer with it."""
    enum = CONTRACT["components"]["schemas"]["InternalError"]["properties"]["code"]["enum"]
    assert "INTERNAL" in enum


def test_fr_bt_5_timeout_is_content_unavailable(stub: Stub) -> None:
    stub.prechecks[SUBMISSION] = precheck_body()
    stub.forced.append(Answer(200, precheck_body(), delay_s=1.0))
    started = time.monotonic()
    with pytest.raises(ContentUnavailable, match="timeout") as info:
        read_precheck(stub, timeout_s=0.2)
    assert time.monotonic() - started < 0.9  # the client gave up; it did not wait for the slow answer
    # The request was sent and the answer was late: that counts, it is not an outage (rule 3, CI-D-006 (3)).
    assert infrastructure_cause(info.value) is None


def test_fr_bt_5_connection_refused_is_content_unavailable() -> None:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]  # closed again when the block ends: nobody listens there
    closed = Stub(base_url=f"http://127.0.0.1:{port}")
    with pytest.raises(ContentUnavailable, match="transport error"):
        read_precheck(closed)


# ── answers the contract does not map (CI-D-003): transient, so the task is replayable after the fix ────────────────
def test_fr_bt_5_wrong_token_401_is_content_unavailable(stub: Stub) -> None:
    stub.prechecks[SUBMISSION] = precheck_body()
    with pytest.raises(ContentUnavailable):
        read_precheck(stub, token="not-the-token")
    assert stub.checked == [(PRECHECK_PATH, 401)]


def test_fr_pl_3_bad_parameter_400_is_content_unavailable(stub: Stub) -> None:
    stub.forced.append(Answer(400, {"code": "VALIDATION_FAILED", "message": "bad evidence_hash"}))
    with pytest.raises(ContentUnavailable):
        read_evidence(stub)
    assert stub.checked == [(EVIDENCE_PATH, 400)]


def test_fr_bt_5_redirect_is_not_followed(stub: Stub) -> None:
    """A redirect would resend the token to the Location host. The client never follows one."""
    # The Location is a live, valid contract path on the same stub, which would answer 200: had the client followed
    # the redirect, it would have made a second request (with the token) and returned a result.
    stub.prechecks[ulid(2999)] = precheck_body(submission_id=ulid(2999))
    target = f"{stub.base_url}/internal/ai/precheck-input/{ulid(2999)}"
    for status in (301, 302, 303, 307, 308):
        stub.forced.append(Answer(status, b"", raw=True, headers={"Location": target}))
        with pytest.raises(ContentUnavailable, match=f"http {status}"):
            read_precheck(stub)
    assert [r["path"] for r in stub.requests] == [f"/internal/ai/precheck-input/{SUBMISSION}"] * 5


@pytest.mark.parametrize(
    "body",
    [
        b"not json " + SECRET_TEXT.encode(),
        b"\xff\xfe",
        json.dumps(precheck_body(extra=SECRET_TEXT)).encode(),  # additionalProperties: false
        json.dumps(precheck_body(items=[])).encode(),  # minItems: 1
        json.dumps(precheck_body(requirements="短")).encode(),  # minLength: 10
        json.dumps(precheck_body(seq=4)).encode(),
        json.dumps(precheck_body(seq=2.0)).encode(),  # JSON Schema counts 2.0 as an integer; we do not
        json.dumps(precheck_body(submission_id=ulid(2999))).encode(),  # not the requested submission
        json.dumps(precheck_body(bounty_id=ulid(1999))).encode(),  # not the task's bounty
        json.dumps([1, 2]).encode(),
    ],
    ids=[
        "not-json",
        "not-utf8",
        "extra-key",
        "no-items",
        "short-requirements",
        "seq-4",
        "seq-float",
        "other-submission",
        "other-bounty",
        "array",
    ],
)
def test_fr_bt_5_unusable_200_is_content_unavailable(stub: Stub, body: bytes, caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)
    stub.forced.append(Answer(200, body, raw=True))
    with pytest.raises(ContentUnavailable) as e:
        read_precheck(stub)
    assert SECRET_TEXT not in str(e.value)
    assert SECRET_TEXT not in _logs(caplog) and "content response invalid" in _logs(caplog)


@pytest.mark.parametrize(
    "snap",
    [
        snapshot(h="cd" * 32),  # 200 for another hash: never use it
        {**snapshot(), "claim_id": ulid(4999)},
        snapshot([{"evidence_id": ulid(3001), "stance": "neutral", "body": SECRET_TEXT}]),
        snapshot([{"evidence_id": ulid(3001), "stance": "support", "body": ""}]),
    ],
    ids=["other-hash", "other-claim", "bad-stance", "empty-body"],
)
def test_fr_pl_3_unusable_200_is_content_unavailable(stub: Stub, snap: dict[str, Any]) -> None:
    stub.forced.append(Answer(200, json.dumps(snap).encode(), raw=True))
    with pytest.raises(ContentUnavailable):
        read_evidence(stub)


def test_fr_bt_5_oversized_answer_is_content_unavailable(stub: Stub) -> None:
    stub.forced.append(Answer(200, b"[" + b"0," * 200 + b"0]", raw=True))

    async def small(s: Stub) -> None:
        async with httpx.AsyncClient(trust_env=False) as client:
            src = HttpContentSource(s.base_url, TOKEN, client, max_body_bytes=100)
            await src.precheck_input(BOUNTY, SUBMISSION)

    with pytest.raises(ContentUnavailable, match="too_large"):
        asyncio.run(small(stub))


# ── FR-BT-11: GET /internal/ai/verify-input/{bounty_id} (CI-D-015 (1)(2)) ─────────────────────────────────────────────
def test_fr_bt_11_verify_input_first_attempt_read_from_the_internal_api(stub: Stub) -> None:
    stub.verifies[BOUNTY] = verify_body()
    assert read_verify(stub) == VerifyInput(
        bounty_id=BOUNTY,
        claim_id=CLAIM,
        claim_title=f"某市自来水含有致癌物 {SECRET_TEXT}",
        requirements="提供 2 个可靠来源，说明发布时间和原始出处。",
        evidence_hash=HASH,
        claim_text=None,
        previous_items=(),
    )
    [req] = stub.requests
    assert req["path"] == f"/internal/ai/verify-input/{BOUNTY}" and req["query"] == {}
    assert req["headers"][TOKEN_HEADER.lower()] == TOKEN
    assert stub.checked == [(VERIFY_PATH, 200)]


def test_fr_bt_11_verify_input_with_previous_items(stub: Stub) -> None:
    stub.verifies[BOUNTY] = verify_body(
        claim_text="正文",
        previous_items=[
            {"stance": "refute", "body": "退回的证据", "source_url": "https://a.example/x"},
            {"stance": "support", "body": "没有来源", "source_url": None},
        ],
    )
    inp = read_verify(stub)
    assert inp.claim_text == "正文"
    assert inp.previous_items == (
        PreviousItem("refute", "退回的证据", "https://a.example/x"),
        PreviousItem("support", "没有来源", None),
    )


def test_fr_bt_11_verify_input_unknown_bounty_404_is_content_changed(stub: Stub) -> None:
    with pytest.raises(ContentChanged):
        read_verify(stub)
    assert stub.checked == [(VERIFY_PATH, 404)]


@pytest.mark.parametrize(
    "body",
    [
        {**verify_body(), "bounty_id": ulid(1999)},
        {k: v for k, v in verify_body().items() if k != "previous_items"},
        {k: v for k, v in verify_body().items() if k != "claim_text"},
        verify_body(requirements="短"),
        verify_body(evidence_hash="ZZ"),
        verify_body(previous_items=[{"stance": "neutral", "body": SECRET_TEXT, "source_url": None}]),
        verify_body(previous_items=[{"stance": "support", "body": SECRET_TEXT}]),
        verify_body(extra=1),
    ],
    ids=["other-bounty", "no-previous", "no-claim-text", "short-req", "bad-hash", "bad-stance", "no-url-key", "extra"],
)
def test_fr_bt_11_verify_input_unusable_200_is_content_unavailable(
    stub: Stub, body: dict[str, Any], caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    stub.forced.append(Answer(200, json.dumps(body).encode(), raw=True))
    with pytest.raises(ContentUnavailable) as e:
        read_verify(stub)
    assert infrastructure_cause(e.value) is None  # counts: 3 retries, then INPUT_UNAVAILABLE + DLQ
    assert SECRET_TEXT not in str(e.value) and SECRET_TEXT not in _logs(caplog)


def test_fr_bt_11_verify_input_server_error_counts_and_gateway_error_is_an_outage(stub: Stub) -> None:
    stub.forced += [Answer(500, b"{}", raw=True), Answer(503, b"", raw=True)]
    with pytest.raises(ContentUnavailable) as e:
        read_verify(stub)
    assert infrastructure_cause(e.value) is None
    with pytest.raises(ContentUnavailable) as e:
        read_verify(stub)
    assert infrastructure_cause(e.value) is not None


def test_fr_bt_11_verify_input_bounty_id_of_the_wrong_shape_makes_no_request(stub: Stub) -> None:
    with pytest.raises(ContentChanged):
        read_verify(stub, bounty_id="not-a-ulid")
    assert stub.requests == []


def test_fr_bt_5_ids_of_the_wrong_shape_make_no_request(stub: Stub) -> None:
    async def go(src: HttpContentSource) -> None:
        with pytest.raises(ContentChanged):
            await src.precheck_input(BOUNTY, "../../admin")
        with pytest.raises(ContentChanged):
            await src.evidence("../x", HASH)
        with pytest.raises(ContentChanged):
            await src.evidence(CLAIM, "ZZ")

    asyncio.run(_with_source(stub, go))
    assert stub.requests == []


def test_fr_bt_5_needs_base_url_and_token() -> None:
    async def go() -> None:
        async with httpx.AsyncClient() as c:
            with pytest.raises(ValueError):
                HttpContentSource("", TOKEN, c)
            with pytest.raises(ValueError):
                HttpContentSource("http://server:8080", "", c)

    asyncio.run(go())


def _logs(caplog: pytest.LogCaptureFixture) -> str:
    fmt = JSONFormatter()
    return "\n".join(fmt.format(r) for r in caplog.records)


def test_fr_bt_5_token_and_bodies_never_logged_or_raised(stub: Stub, caplog: pytest.LogCaptureFixture) -> None:
    caplog.set_level(logging.DEBUG)
    errors: list[str] = []
    stub.prechecks[SUBMISSION] = precheck_body()
    stub.forced += [
        Answer(503, SECRET_TEXT.encode(), raw=True),
        Answer(404, {"code": "NOT_FOUND", "message": SECRET_TEXT}),
        Answer(200, b"{" + SECRET_TEXT.encode(), raw=True),
    ]
    for _ in range(3):
        with pytest.raises((ContentUnavailable, ContentChanged)) as e:
            read_precheck(stub)
        errors.append(str(e.value))
    read_precheck(stub)  # and a good read
    out = _logs(caplog) + "\n".join(errors)
    assert "content" in out  # the logs were really captured
    assert TOKEN not in out and SECRET_TEXT not in out


# ── through the engine: the error codes of CI-D-001 (3) ────────────────────────────────────────────────────────────
def _engine_run(stub: Stub, task: dict[str, Any], handler: Any, script: list[Reply]) -> Any:
    async def go() -> Any:
        async with httpx.AsyncClient(trust_env=False) as client:
            src = HttpContentSource(stub.base_url, TOKEN, client)
            name = "ai.precheck_requested" if handler is handle_precheck else "ai.summary_requested"
            rig = make_rig(handlers={name: handler}, provider=FakeProvider(script=script), content=src)
            rig.kafka.feed(Msg(raw(task), offset=0))
            await run_until(rig, lambda: len(rig.results()) == 1)
            return rig

    return asyncio.run(go())


def summary_task() -> dict[str, Any]:
    return {
        "event_id": "22222222-2222-4222-8222-000000000001",
        "event_type": "ai.summary_requested",
        "event_version": 1,
        "occurred_at": "2026-12-22T08:30:00Z",
        "aggregate_type": "claim",
        "aggregate_id": CLAIM,
        "producer": "server",
        "payload": {"task_id": ulid(1), "claim_id": CLAIM, "evidence_hash": HASH},
    }


def test_fr_bt_5_engine_precheck_over_http_publishes_the_result(stub: Stub, validator: EventValidator) -> None:
    stub.prechecks[SUBMISSION] = precheck_body()
    rig = _engine_run(stub, distinct_precheck_task(1, round_=3), handle_precheck, [Reply(PASS)])
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed" and ev["payload"]["round"] == 3
    assert validator.errors(ev) == []
    data = rig.provider.calls[0].data
    assert data["note"] == f"补充说明 {SECRET_TEXT}" and data["items"][0]["material_count"] == 2
    assert SECRET_TEXT not in rig.provider.calls[0].instructions


def test_fr_bt_5_engine_server_error_retries_then_input_unavailable_with_dlq(stub: Stub) -> None:
    """500 is not on the infrastructure list (rule 3): it counts, 3 retries, then the DLQ."""
    stub.forced += [Answer(500, b"", raw=True) for _ in range(4)]
    rig = _engine_run(stub, distinct_precheck_task(1), handle_precheck, [Reply(PASS)])
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is True
    assert len(stub.requests) == 4 and rig.sleep.delays == [1.0, 5.0, 30.0]
    assert len(rig.pub.on(DLQ)) == 1 and rig.provider.calls == []


@pytest.mark.parametrize("status", [502, 503, 504])
def test_nfr_mq_engine_gateway_errors_are_waited_out_not_counted(stub: Stub, status: int) -> None:
    """502/503/504 of the content API are an outage (rule 3): 6 of them (1+5+30+30+30+30 s on the fake clock) and
    then the answer; nothing is dead-lettered and the model is called once."""
    stub.prechecks[SUBMISSION] = precheck_body()
    stub.forced += [Answer(status, b"", raw=True) for _ in range(6)]
    rig = _engine_run(stub, distinct_precheck_task(1), handle_precheck, [Reply(PASS)])
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert len(stub.requests) == 7 and rig.sleep.delays == [1.0, 5.0, 30.0, 30.0, 30.0, 30.0]
    assert rig.pub.on(DLQ) == [] and len(rig.provider.calls) == 1


def test_fr_bt_5_engine_unknown_submission_is_final_without_dlq(stub: Stub) -> None:
    rig = _engine_run(stub, distinct_precheck_task(1), handle_precheck, [Reply(PASS)])
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is False
    assert len(stub.requests) == 1 and rig.pub.on(DLQ) == [] and rig.provider.calls == []


def test_fr_pl_3_engine_summary_over_http_and_content_changed(stub: Stub, validator: EventValidator) -> None:
    stub.evidence[CLAIM] = snapshot()
    rig = _engine_run(
        stub, summary_task(), handle_summary, [Reply({"summary": "支持方提到官网通告，反对方指出数字被改动。"})]
    )
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed" and ev["payload"]["evidence_hash"] == HASH
    assert validator.errors(ev) == []

    stub.evidence[CLAIM] = snapshot(h="cd" * 32)  # the evidence changed after the task was created
    rig = _engine_run(stub, summary_task(), handle_summary, [Reply({"summary": "x"})])
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is False
    assert rig.pub.on(DLQ) == [] and rig.provider.calls == []

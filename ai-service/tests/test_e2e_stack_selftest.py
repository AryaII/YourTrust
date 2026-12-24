"""Self-test of tests/test_e2e_stack.py: its checks run against a stub of the Go server, so a bug in the host check
is caught in CI and not first on the owner's host. The stub follows our reading of `api/openapi.yaml` and
`api/internal.openapi.yaml`; the real check against the Go server is the host run (README)."""

from __future__ import annotations

import hashlib
import json
import threading
import time
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest

from yt_ai.content import PrecheckInput
from yt_ai.tasks.summary import count_note

from . import test_e2e_stack as e2e

TOKEN = "stub-internal-token-0123456789abcdef"


class Stub:
    def __init__(self, precheck_delay_s: float = 0.2, precheck_result: str = "pass") -> None:
        self.n = 0
        self.bounties: dict[str, dict[str, Any]] = {}
        self.claims: dict[str, list[dict[str, str]]] = {}
        self.delay = precheck_delay_s
        self.result = precheck_result
        self.idempotency_keys: list[str] = []
        self.fail_topup = False
        self.registrations = 0
        self.creators: dict[str, str] = {}  # claim id -> creator token
        self.voters: set[tuple[str, str]] = set()  # (claim id, token) with a credibility vote
        self.summary_asked: dict[str, float] = {}  # claim id -> when the first read asked for a summary

    def ulid(self) -> str:
        self.n += 1
        return "01" + f"{self.n:024d}".replace("0", "A")


def contract_hash(items: list[dict[str, str]]) -> str:
    out = b""
    for e in sorted(items, key=lambda e: e["id"].encode()):
        out += f"{e['id']}\x1f{e['stance']}\x1f{hashlib.sha256(e['body'].encode()).hexdigest()}\n".encode()
    return hashlib.sha256(out).hexdigest()


def handler(st: Stub) -> type[BaseHTTPRequestHandler]:
    class H(BaseHTTPRequestHandler):
        def log_message(self, *_: Any) -> None:
            pass

        def send(self, code: int, obj: Any = None) -> None:
            b = json.dumps(obj).encode() if obj is not None else b""
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(b)))
            self.end_headers()
            self.wfile.write(b)

        def do_POST(self) -> None:
            n = int(self.headers.get("Content-Length") or 0)
            b = json.loads(self.rfile.read(n) or b"null")
            p = self.path.split("/")
            if not self.path.startswith("/mock-gateway/"):
                st.idempotency_keys.append(self.headers.get("Idempotency-Key", ""))
            if self.path == "/api/v1/auth/register":
                assert {"nickname", "password", "channel"} <= b.keys()
                st.registrations += 1
                return self.send(201, {"access_token": st.ulid(), "user": {"id": st.ulid()}})
            if self.path == "/api/v1/topup":
                if st.fail_topup:
                    return self.send(503, {"code": "INTERNAL"})
                return self.send(201, {"id": st.ulid()})
            if self.path.startswith("/mock-gateway/topup/") and p[-1] == "pay":
                self.send_response(303)
                self.send_header("Location", "/mock-gateway/topup/" + p[-2])
                self.send_header("Content-Length", "0")
                self.end_headers()
                return None
            if self.path == "/api/v1/claims":
                c = st.ulid()
                st.claims[c] = []
                st.creators[c] = self.headers.get("Authorization", "")
                return self.send(201, {"claim": {"id": c}})
            if self.path == "/api/v1/bounties":
                bid = st.ulid()
                st.bounties[bid] = {"req": b["acceptance_criteria"], "mode": b["mode"]}
                return self.send(201, {"bounty": {"id": bid}})
            if p[-1] == "votes":
                assert b == {"kind": "credibility", "value": "credible"}
                st.voters.add((p[-2], self.headers.get("Authorization", "")))
                return self.send(200, {})
            if p[-1] == "take":
                return self.send(200, {})
            if p[-1] == "submit":
                st.bounties[p[-2]].update(sub=st.ulid(), body=b, at=time.monotonic())
                return self.send(200, {})
            if p[-1] == "evidences":
                e = {"id": st.ulid(), "stance": b["stance"], "body": b["body"]}
                st.claims[p[-2]].append(e)
                return self.send(201, e)
            return self.send(404, {"code": "NOT_FOUND"})

        def do_GET(self) -> None:
            path, _, query = self.path.partition("?")
            p = path.split("/")
            if path.startswith("/api/v1/bounties/"):
                bt = st.bounties[p[-1]]
                done = time.monotonic() - bt["at"] > st.delay
                status = st.result if done else "pending"
                return self.send(
                    200,
                    {
                        "bounty": {"status": "pending_acceptance" if done else "ai_precheck"},
                        "submissions": [{"id": bt["sub"], "precheck_status": status}],
                    },
                )
            if path.startswith("/api/v1/claims/") and p[-1] == "ai-summary":
                c, who = p[-2], self.headers.get("Authorization", "")
                if (c, who) not in st.voters and st.creators[c] != who:
                    return self.send(403, {"code": "VOTE_REQUIRED_FOR_SUMMARY", "message": "x"})
                asked = st.summary_asked.setdefault(c, time.monotonic())
                if time.monotonic() - asked < st.delay:
                    return self.send(503, {"code": "AI_UNAVAILABLE", "message": "x"})
                n = len(st.claims[c])
                text, refs = e2e.expected_fake_summary([(e["id"], e["stance"]) for e in st.claims[c]])
                out = {"claim_id": c, "summary": count_note(n) + text, "generated_at": "2026-12-23T00:00:00Z",
                       "evidence_count": n, "model": "fake-1", "references": refs}  # fmt: skip
                return self.send(200, out)
            if path.startswith("/internal/ai/"):
                if self.headers.get("X-Internal-Token") != TOKEN:
                    return self.send(401, {"code": "UNAUTHORIZED", "message": "token"})
                if p[3] == "precheck-input":
                    for bid, bt in st.bounties.items():
                        if bt.get("sub") == p[4]:
                            b = bt["body"]
                            items = [
                                {"stance": i["stance"], "body": i["body"], "source_url": i.get("source_url"),
                                 "material_count": 0}
                                for i in b["evidence"]
                            ]  # fmt: skip
                            out = {"bounty_id": bid, "submission_id": p[4], "seq": 1, "requirements": bt["req"],
                                   "note": b.get("note"), "items": items}  # fmt: skip
                            return self.send(200, out)
                    return self.send(404, {"code": "NOT_FOUND", "message": "submission"})
                if p[3] == "evidence":
                    ev = st.claims.get(p[4])
                    if ev is None:
                        return self.send(404, {"code": "NOT_FOUND", "message": "claim"})
                    h = query.removeprefix("evidence_hash=")
                    if h != contract_hash(ev):
                        return self.send(409, {"code": "CONTENT_CHANGED", "message": "hash"})
                    items = [{"evidence_id": e["id"], "stance": e["stance"], "body": e["body"]} for e in
                             sorted(ev, key=lambda e: e["id"].encode())]  # fmt: skip
                    return self.send(200, {"claim_id": p[4], "evidence_hash": h, "items": items})
            return self.send(404, {"code": "NOT_FOUND"})

    return H


@pytest.fixture
def stub(monkeypatch: pytest.MonkeyPatch) -> Iterator[Stub]:
    st = Stub()
    srv = ThreadingHTTPServer(("127.0.0.1", 0), handler(st))
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    monkeypatch.setenv("AI_SERVICE_TOKEN", TOKEN)
    monkeypatch.setenv("YT_AI_CONTENT_BASE_URL", f"http://127.0.0.1:{srv.server_address[1]}")
    monkeypatch.delenv("YT_E2E_API_URL", raising=False)
    monkeypatch.setattr(e2e, "_seed", [])
    monkeypatch.setattr(e2e, "_seed_error", [])
    monkeypatch.setattr(e2e, "POLL_S", 0.02)
    yield st
    srv.shutdown()
    srv.server_close()


def test_e2e_script_passes_against_a_contract_stub(stub: Stub, capsys: pytest.CaptureFixture[str]) -> None:
    assert e2e.main() == 0
    out = capsys.readouterr().out
    assert "7 passed, 0 failed" in out
    assert TOKEN not in out
    assert all(8 <= len(k) <= 64 for k in stub.idempotency_keys)  # conventions §6 on every POST
    (bt,) = stub.bounties.values()  # seeded once per run, shared by every check
    assert bt["mode"] == "human"


def test_e2e_script_reports_a_skipped_precheck(stub: Stub, capsys: pytest.CaptureFixture[str]) -> None:
    """B9b (ai.task_failed) is a failure of the host check, with a hint in the message."""
    stub.result = "skipped"
    assert e2e.main() == 1
    out = capsys.readouterr().out
    assert "FAIL test_fr_bt_5_e2e_submission_prechecked_through_kafka" in out and "'skipped'" in out
    assert "6 passed, 1 failed" in out


def test_e2e_contract_hash_oracle_matches_the_contract_text() -> None:
    """No evidence: SHA-256 of the empty string (api/internal.openapi.yaml EvidenceHash)."""
    assert e2e.contract_evidence_hash([]) == hashlib.sha256(b"").hexdigest()
    one = [{"id": "01" + "A" * 24, "stance": "support", "body": "正文"}]
    assert e2e.contract_evidence_hash([("01" + "A" * 24, "support", "正文")]) == contract_hash(one)


def test_e2e_script_seeds_once_even_when_seeding_fails(stub: Stub, capsys: pytest.CaptureFixture[str]) -> None:
    """A failed seed is reported by every check but tried once (no 12 registrations against the 10/min limit)."""
    stub.fail_topup = True
    assert e2e.main() == 1
    out = capsys.readouterr().out
    assert "0 passed, 7 failed" in out
    assert out.count("seeding failed earlier") == 6
    assert stub.registrations == 2


def test_e2e_differences_names_fields_not_values() -> None:
    a = PrecheckInput("b", "s", 1, "要求文本", e2e.SUBMITTED, note="甲")
    b = PrecheckInput("b", "s", 2, "要求文本", e2e.SUBMITTED, note="乙")
    assert e2e.differences(a, b) == "seq, note"
    assert e2e.differences([1], [1, 2]) == "1 items, expected 2"

"""End-to-end check of FR-BT-5 and FR-PL-3 on the running compose stack (owner update 2026-12-23, "later" item 3).

What it proves, against the real Go server and the real ai-service settings (no stub):

- `HttpContentSource` reads a real submission over `GET /internal/ai/precheck-input/{submission_id}` (a1's route) and
  the evidence snapshot over `GET /internal/ai/evidence/{claim_id}` (a2's route) with the token from
  `AI_SERVICE_TOKEN`; 404 and 409 become `ContentChanged`, a wrong token becomes `ContentUnavailable`.
- FR-BT-5 end to end: a submission through the public API ends with `precheck_status = pass` and the bounty in
  `pending_acceptance` (B7 → B9). That is outbox → relay → `bounty.submitted` → ai-task-dispatcher →
  `ai.precheck_requested` → ai-service (fake model) → `ai.precheck_completed` → Go result handler.

Data is seeded through the public API (two new users, a mock top-up, a claim, a bounty, a take, a submission,
evidence), with random nicknames, so runs never collide. The expected `evidence_hash` is computed here from the
contract's algorithm (`components.schemas.EvidenceHash`) as a test oracle; ai-service itself never computes it.

Where it runs: inside the compose network only. `server:8080` is not published and Nginx answers 404 for
`/internal/`, so the owner runs it in a one-off ai-service container (the image has no pytest; this file runs as a
plain script there). Commands: ai-service/README.md, "End-to-end check on the host".

Under pytest (CI, sandbox) it is marked `e2e`, deselected by default and skipped unless `YT_E2E=1`.
"""

from __future__ import annotations

import asyncio
import hashlib
import os
import secrets
import sys
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Any

import httpx

from yt_ai import config
from yt_ai.content import ContentChanged, ContentUnavailable, EvidenceItem, PrecheckInput, PrecheckItem
from yt_ai.content_http import HttpContentSource
from yt_ai.providers import CompletionRequest, fake_summary
from yt_ai.tasks.summary import count_note

try:  # the ai-service image has no pytest: the file must also import without it
    import pytest

    pytestmark = [
        pytest.mark.e2e,
        pytest.mark.skipif(os.environ.get("YT_E2E") != "1", reason="host end-to-end check: set YT_E2E=1"),
    ]
except ImportError:  # pragma: no cover - only inside the container
    pass

WAIT_S = float(os.environ.get("YT_E2E_WAIT_S", "90"))  # outbox poll + two Kafka hops + the result handler
POLL_S = 1.0
PASSWORD = "e2e-Passw0rd-" + secrets.token_hex(4)  # random per run, never printed
REQUIREMENTS = "请提供至少 1 条带原始出处链接的证据，并说明发布时间。"
NOTE = "端到端检查：两条证据，一条支持一条反驳。"
SUBMITTED = (
    PrecheckItem("support", "市政府官网 2026-12-01 发布通告，原文写明了 3 项措施。", "https://example.org/a", 0),
    PrecheckItem("refute", "转载文章把措施数量写成了 5 项，与原文不符。", "https://example.org/b", 0),
)


# ── public API helpers ──────────────────────────────────────────────────────────────────────────────────────────────
@dataclass
class Api:
    """Public API of the Go server (`api/openapi.yaml`), called directly on server:8080 inside the compose network."""

    base: str
    http: httpx.Client = field(default_factory=lambda: httpx.Client(timeout=10.0, trust_env=False))

    def call(self, method: str, path: str, token: str | None = None, body: Any = None, want: int = 200) -> Any:
        headers = {"Idempotency-Key": uuid.uuid4().hex} if method == "POST" else {}
        if token:
            headers["Authorization"] = "Bearer " + token
        r = self.http.request(method, self.base + path, json=body, headers=headers)
        if r.status_code != want:
            code = _error_code(r)  # only the error code, never a body (it may echo user text)
            raise AssertionError(f"{method} {_route(path)}: HTTP {r.status_code} {code}, expected {want}")
        return r.json() if r.content else None

    def user(self, tag: str) -> tuple[str, str]:
        """Registers a new user; returns (user id, access token)."""
        nick = f"e2e{tag}{secrets.token_hex(4)}"
        out = self.call(
            "POST",
            "/api/v1/auth/register",
            body={"nickname": nick, "email": f"{nick}@example.com", "password": PASSWORD, "channel": "web"},
            want=201,
        )
        return out["user"]["id"], out["access_token"]

    def claim(self, token: str, title: str) -> str:
        """Creates a claim with a unique title (domain `other`); returns its id (`ClaimDetail.claim.id`)."""
        body = {"title": f"{title} {secrets.token_hex(3)}", "domain": "other"}
        return str(self.call("POST", "/api/v1/claims", token, body, want=201)["claim"]["id"])


def _error_code(r: httpx.Response) -> str:
    try:
        return str(r.json().get("code", "?"))
    except (ValueError, AttributeError):
        return "?"


def _route(path: str) -> str:
    """The path with ids replaced, for messages."""
    return "/".join("{id}" if len(p) == 26 else p for p in path.split("/"))


def contract_evidence_hash(items: list[tuple[str, str, str]]) -> str:
    """Test oracle: `components.schemas.EvidenceHash` of api/internal.openapi.yaml over (id, stance, body)."""
    out = b""
    for eid, stance, body in sorted(items, key=lambda i: i[0].encode()):
        out += eid.encode() + b"\x1f" + stance.encode() + b"\x1f"
        out += hashlib.sha256(body.encode()).hexdigest().encode() + b"\x0a"
    return hashlib.sha256(out).hexdigest()


# ── seeding ─────────────────────────────────────────────────────────────────────────────────────────────────────────
@dataclass(frozen=True)
class Seed:
    poster_token: str
    taker_token: str
    claim_id: str
    bounty_id: str
    submission_id: str


_seed: list[Seed] = []
_seed_error: list[BaseException] = []  # a failed seed is not retried by every check


def settings() -> config.Settings:
    s = config.load()
    assert s.internal_token, "AI_SERVICE_TOKEN is not set in this container"
    assert s.content_base_url, "YT_AI_CONTENT_BASE_URL is not set in this container"
    return s


def api() -> Api:
    return Api(os.environ.get("YT_E2E_API_URL", settings().content_base_url).rstrip("/"))


def seeded() -> Seed:
    """Poster (topped up), claim, human bounty, taker takes and submits. Created once per run."""
    if _seed:
        return _seed[0]
    if _seed_error:
        raise AssertionError(f"seeding failed earlier: {_seed_error[0]}")
    try:
        _seed.append(_make_seed())
    except Exception as e:
        _seed_error.append(e)
        raise
    return _seed[0]


def _make_seed() -> Seed:
    a = api()
    _, poster = a.user("p")
    _, taker = a.user("t")
    order = a.call("POST", "/api/v1/topup", poster, {"amount_cny": 10}, want=201)
    r = a.http.post(f"{a.base}/mock-gateway/topup/{order['id']}/pay")  # YT_ENV=dev mock payment page
    assert r.status_code == 303, f"mock payment: HTTP {r.status_code} (is YT_ENV=dev in .env?)"
    claim_id = a.claim(poster, "端到端检查说法")
    deadline = (datetime.now(UTC) + timedelta(days=2)).isoformat().replace("+00:00", "Z")
    body = {"claim_id": claim_id, "reward": 10, "acceptance_criteria": REQUIREMENTS, "deadline": deadline}
    bounty = a.call("POST", "/api/v1/bounties", poster, body | {"mode": "human"}, want=201)
    bounty_id = bounty["bounty"]["id"]
    a.call("POST", f"/api/v1/bounties/{bounty_id}/take", taker)
    evidence = [{"stance": i.stance, "body": i.body, "source_url": i.source_url} for i in SUBMITTED]
    a.call("POST", f"/api/v1/bounties/{bounty_id}/submit", taker, {"evidence": evidence, "note": NOTE})
    detail = a.call("GET", f"/api/v1/bounties/{bounty_id}", poster)
    (sub,) = detail["submissions"]
    return Seed(poster, taker, claim_id, bounty_id, sub["id"])


def expected_fake_summary(evidence: list[tuple[str, str]]) -> tuple[str, list[dict[str, Any]]]:
    """What the dev fake model answers for these (evidence_id, stance) items: the snapshot is ordered by id ascending
    (api/internal.openapi.yaml), and the fake reads only ids and stances."""
    items = [{"id": i, "stance": st} for i, st in sorted(evidence, key=lambda e: e[0].encode())]
    req = CompletionRequest(task="summary", instructions="", data={"items": items}, response_schema={})
    out = fake_summary(req)
    return str(out["summary"]), list(out["references"])


def differences(got: Any, want: Any) -> str:
    """Names of the differing fields, without their values (they may hold user text): the plain-script mode has no
    pytest assertion rewriting."""
    if isinstance(got, list) and isinstance(want, list):
        if len(got) != len(want):
            return f"{len(got)} items, expected {len(want)}"
        return "; ".join(
            f"item {i}: {differences(g, w)}" for i, (g, w) in enumerate(zip(got, want, strict=True)) if g != w
        )
    if hasattr(got, "__dataclass_fields__") and type(got) is type(want):
        return ", ".join(f for f in got.__dataclass_fields__ if getattr(got, f) != getattr(want, f))
    return f"{type(got).__name__} differs from {type(want).__name__}"


async def with_source(fn: Callable[[HttpContentSource], Any], token: str | None = None) -> Any:
    s = settings()
    async with httpx.AsyncClient(follow_redirects=False, trust_env=False) as client:
        return await fn(HttpContentSource(s.content_base_url, token or s.internal_token, client))


# ── FR-BT-5 ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_e2e_precheck_input_from_the_real_route() -> None:
    seed = seeded()
    got = asyncio.run(with_source(lambda src: src.precheck_input(seed.bounty_id, seed.submission_id)))
    want = PrecheckInput(
        bounty_id=seed.bounty_id,
        submission_id=seed.submission_id,
        seq=1,
        requirements=REQUIREMENTS,
        items=SUBMITTED,
        note=NOTE,
    )
    assert got == want, "differs in: " + differences(got, want)


def test_fr_bt_5_e2e_unknown_submission_is_content_changed() -> None:
    seed = seeded()
    unknown = "01" + "Z" * 24
    try:
        asyncio.run(with_source(lambda src: src.precheck_input(seed.bounty_id, unknown)))
    except ContentChanged:
        return
    raise AssertionError("an unknown submission must raise ContentChanged (404)")


def test_fr_bt_5_e2e_wrong_token_is_content_unavailable() -> None:
    seed = seeded()
    wrong = "wrong-" + secrets.token_hex(16)
    try:
        asyncio.run(with_source(lambda src: src.precheck_input(seed.bounty_id, seed.submission_id), token=wrong))
    except ContentUnavailable:
        return
    raise AssertionError("a wrong token must raise ContentUnavailable (401)")


def test_fr_bt_5_e2e_submission_prechecked_through_kafka() -> None:
    """B7 → B9 through the whole chain. With YT_AI_PROVIDER=fake and YT_ENV=dev the model always answers pass."""
    seed = seeded()
    a = api()
    deadline = time.monotonic() + WAIT_S
    last: tuple[str, str] = ("", "")
    while time.monotonic() < deadline:
        d = a.call("GET", f"/api/v1/bounties/{seed.bounty_id}", seed.poster_token)
        last = (d["bounty"]["status"], d["submissions"][0]["precheck_status"])
        if last[1] != "pending":
            break
        time.sleep(POLL_S)
    assert last == ("pending_acceptance", "pass"), (
        f"bounty status/precheck_status = {last} after {WAIT_S:.0f} s; 'skipped' means ai.task_failed (see the "
        "ai-service log for the error_code; INVALID_OUTPUT: ai-service did not get YT_ENV=dev, CI-D-005), "
        "('ai_precheck', 'pending') means a hop is down (worker, ai-service)"
    )


# ── FR-PL-3 ───────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_e2e_evidence_snapshot_from_the_real_route() -> None:
    seed = seeded()
    a = api()
    claim_id = a.claim(seed.poster_token, "端到端证据快照")
    created = []
    for token, item in ((seed.poster_token, SUBMITTED[0]), (seed.taker_token, SUBMITTED[1])):
        ev = a.call(
            "POST",
            f"/api/v1/claims/{claim_id}/evidences",
            token,
            {"stance": item.stance, "body": item.body, "source_url": item.source_url},
            want=201,
        )
        created.append((ev["id"], ev["stance"], ev["body"]))
    h = contract_evidence_hash(created)
    got = asyncio.run(with_source(lambda src: src.evidence(claim_id, h)))
    want = [EvidenceItem(i, s, b) for i, s, b in sorted(created, key=lambda c: c[0].encode())]
    assert got == want, "differs in: " + differences(got, want)

    stale = contract_evidence_hash(created[:1])  # the snapshot before the second item: the claim has changed since
    try:
        asyncio.run(with_source(lambda src: src.evidence(claim_id, stale)))
    except ContentChanged:
        pass
    else:
        raise AssertionError("a stale evidence_hash must raise ContentChanged (409)")


def test_fr_pl_3_e2e_summary_after_vote_through_kafka() -> None:
    """E58 then E57 → 200: no vote → 403 with no summary; after a credibility vote the first read asks for a summary
    (503 AI_UNAVAILABLE) and, once ai.summary_requested → ai-service → ai.summary_completed → ai-result-handler has
    run, the read answers 200 with the fake model's summary behind the code's count note (2 items < 3)."""
    seed = seeded()
    a = api()
    claim_id = a.claim(seed.poster_token, "端到端总结")
    created: list[tuple[str, str]] = []
    for item in SUBMITTED:
        body = {"stance": item.stance, "body": item.body, "source_url": item.source_url}
        ev = a.call("POST", f"/api/v1/claims/{claim_id}/evidences", seed.poster_token, body, want=201)
        created.append((str(ev["id"]), item.stance))
    path = f"/api/v1/claims/{claim_id}/ai-summary"
    r = a.http.get(a.base + path, headers={"Authorization": "Bearer " + seed.taker_token})
    assert (r.status_code, _error_code(r)) == (403, "VOTE_REQUIRED_FOR_SUMMARY"), f"before voting: {r.status_code}"
    assert "summary" not in r.json(), "E58: a 403 carries no summary"
    vote = {"kind": "credibility", "value": "credible"}
    a.call("POST", f"/api/v1/claims/{claim_id}/votes", seed.taker_token, vote)

    deadline = time.monotonic() + WAIT_S
    seen: list[int] = []
    while time.monotonic() < deadline:
        r = a.http.get(a.base + path, headers={"Authorization": "Bearer " + seed.taker_token})
        seen.append(r.status_code)
        if r.status_code == 200:
            break
        assert (r.status_code, _error_code(r)) == (503, "AI_UNAVAILABLE"), f"while waiting: {r.status_code}"
        time.sleep(POLL_S)
    assert seen[-1] == 200, f"no summary after {WAIT_S:.0f} s (503 throughout: a hop is down or the task failed)"
    out = r.json()
    text, refs = expected_fake_summary(created)
    want = count_note(2) + text
    assert out["claim_id"] == claim_id and out["evidence_count"] == 2, "claim_id or evidence_count differs"
    assert out["summary"] == want, f"summary differs ({len(out['summary'])} chars, expected {len(want)})"
    # CI-C-008 (9): the fake cites both items; the server returns them as `references` (absent before a2's change).
    if "references" in out:
        assert out["references"] == refs, f"references differ: {differences(out['references'], refs)}"
    r = a.http.get(a.base + path, headers={"Authorization": "Bearer " + seed.poster_token})
    assert r.status_code == 200, f"the creator reads without a vote (CI-C-003 (3)): {r.status_code}"


def test_fr_pl_3_e2e_claim_without_evidence_is_an_empty_snapshot() -> None:
    seed = seeded()
    claim_id = api().claim(seed.poster_token, "端到端空快照")
    empty = hashlib.sha256(b"").hexdigest()
    got = asyncio.run(with_source(lambda src: src.evidence(claim_id, empty)))
    assert got == [], f"{len(got)} items, expected 0"


# ── plain-script runner (the container has no pytest) ───────────────────────────────────────────────────────────────
def main() -> int:
    tests = [(n, f) for n, f in globals().items() if n.startswith("test_") and callable(f)]
    failed = 0
    for name, fn in tests:
        try:
            fn()
        except Exception as e:  # report every check, then exit non-zero
            failed += 1
            print(f"FAIL {name}: {type(e).__name__}: {e}", flush=True)
        else:
            print(f"PASS {name}", flush=True)
    print(f"{len(tests) - failed} passed, {failed} failed", flush=True)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())

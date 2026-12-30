"""FR-PL-3: the summary handler, its prompts and the output check (docs/phase1-a3-brief.md "Summary").

The 403 before voting (E58) and the "AI 暂不可用" display (E57) belong to Go (agent B) and the frontend (agent C).
Here we prove that ai-service echoes `claim_id` and `evidence_hash`, keeps the 300-character limit and the
"fewer than 3 items" note in code, degrades to `ai.task_failed` when it must, and exposes no route with a summary.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
from typing import Any, cast

import pytest
from fastapi.routing import APIRoute

from yt_ai.config import Settings
from yt_ai.content import EvidenceItem, FakeContentSource
from yt_ai.engine import event_id
from yt_ai.events import EventValidator
from yt_ai.main import HANDLERS, create_app
from yt_ai.providers import FakeProvider, MaskingProvider, fake_summary, from_settings
from yt_ai.providers.fake import Fail, Reply
from yt_ai.tasks import summary
from yt_ai.tasks.summary import (
    FEW_ITEMS,
    INSTRUCTIONS,
    MAX_MODEL_CHARS,
    MAX_SUMMARY_CHARS,
    NO_EVIDENCE_SUMMARY,
    PROMPT_VERSION,
    REPAIR_INSTRUCTIONS,
    RESPONSE_SCHEMA,
    clean_references,
    count_note,
    handle_summary,
    no_text_summary,
)

from .engine_kit import DLQ, Msg, Rig, make_rig, raw, run_until, ulid

HASH = "3f" * 32
OTHER_HASH = "a0" * 32
SUMMARY = (
    "支持方的证据提到市政府官网在 12 月 1 日发布了通告；反对方的证据认为通告内容被转述时改动了数字。"
    "双方对发布日期一致。"
)
ITEMS = [
    EvidenceItem(ulid(3001), "support", "市政府官网 2026-12-01 发布通告，原文写明了 3 项措施。"),
    EvidenceItem(ulid(3002), "refute", "转载文章把措施数量写成了 5 项，与原文不符。"),
    EvidenceItem(ulid(3003), "support", "通讯社 2026-12-02 报道引用了同一份通告。"),
]

# Snapshot of the prompts (architecture §10.3: regression on each prompt change). Changing a prompt must change
# PROMPT_VERSION and these hashes on purpose, and add a journal line.
PROMPT_SNAPSHOT = {
    "version": "summary-v2",
    "instructions": "e16d49807a8cc157c551cbdaba60d3e04fb27a0c051d05adfdbd4a9b505c5724",
    "repair": "c3b9fec68227fec389cd91c4cefad53e5e8b0f5622730f84c20ea9be1b547835",
}


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def summary_task(n: int = 1, evidence_hash: str = HASH, request_id: str | None = "req-0001") -> dict[str, Any]:
    """Task and claim ids differ, so a swapped id is caught."""
    return {
        "event_id": f"22222222-2222-4222-8222-{n:012d}",
        "event_type": "ai.summary_requested",
        "event_version": 1,
        "occurred_at": "2026-12-22T08:30:00Z",
        "aggregate_type": "claim",
        "aggregate_id": ulid(1000 + n),
        "request_id": request_id,
        "producer": "server",
        "payload": {"task_id": ulid(n), "claim_id": ulid(1000 + n), "evidence_hash": evidence_hash},
    }


class ClaimRecordingSource(FakeContentSource):
    """Also records the claim id each evidence read receives (the base fake keys on the hash only)."""

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        super().__init__(*args, **kwargs)
        self.claims: list[str] = []

    async def evidence(self, claim_id: str, evidence_hash: str) -> list[EvidenceItem]:
        self.claims.append(claim_id)
        return await super().evidence(claim_id, evidence_hash)


def source(items: list[EvidenceItem] | None = None, **kw: Any) -> ClaimRecordingSource:
    return ClaimRecordingSource(evidence={HASH: list(ITEMS if items is None else items)}, **kw)


def rig_for(provider: FakeProvider, src: FakeContentSource | None = None, **settings: Any) -> Rig:
    return make_rig(
        handlers={"ai.summary_requested": handle_summary}, provider=provider, content=src or source(), **settings
    )


def feed(rig: Rig, *tasks: dict[str, Any]) -> None:
    rig.kafka.feed(*(Msg(raw(t), offset=i, key=t["aggregate_id"].encode()) for i, t in enumerate(tasks)))


def assert_valid(rig: Rig, validator: EventValidator) -> None:
    for ev in rig.results():
        assert validator.errors(ev) == [], ev
        assert ev["producer"] == "ai-service"
        if ev["event_type"] == "ai.summary_completed":
            assert len(ev["payload"]["summary"]) <= MAX_SUMMARY_CHARS


# ── prompts ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_prompt_snapshot() -> None:
    assert PROMPT_VERSION == PROMPT_SNAPSHOT["version"]
    assert hashlib.sha256(INSTRUCTIONS.encode()).hexdigest() == PROMPT_SNAPSHOT["instructions"]
    assert hashlib.sha256(REPAIR_INSTRUCTIONS.encode()).hexdigest() == PROMPT_SNAPSHOT["repair"]


def test_fr_pl_3_prompt_is_provider_neutral_and_never_judges_truth() -> None:
    for text in (INSTRUCTIONS, REPAIR_INSTRUCTIONS):
        low = text.lower()
        for vendor in ("qwen", "claude", "anthropic", "openai", "gpt", "tongyi"):
            assert vendor not in low
        assert f"不超过 {MAX_MODEL_CHARS} 字" in text  # the prompt asks for the limit the schema enforces
    assert "你绝不判断这条说法是真是假" in INSTRUCTIONS
    assert "不补充证据里没有的事实" in INSTRUCTIONS
    assert REPAIR_INSTRUCTIONS.startswith(INSTRUCTIONS)


def test_fr_pl_3_length_budget_leaves_room_for_the_count_note() -> None:
    assert RESPONSE_SCHEMA["properties"]["summary"]["maxLength"] == MAX_MODEL_CHARS
    for n in range(1, FEW_ITEMS):
        assert len(count_note(n)) + MAX_MODEL_CHARS <= MAX_SUMMARY_CHARS
        assert str(n) in count_note(n)
    assert len(NO_EVIDENCE_SUMMARY) <= MAX_SUMMARY_CHARS


def test_fr_pl_3_handler_is_registered_in_the_app() -> None:
    assert HANDLERS["ai.summary_requested"] is handle_summary


# ── happy path ──────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_summary_published_with_ids_echoed(validator: EventValidator) -> None:
    provider = FakeProvider(
        model="model-from-config", script=[Reply({"summary": SUMMARY}, tokens_in=300, tokens_out=90)]
    )
    src = source()
    rig = rig_for(provider, src)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert src.calls == [("read", HASH)]  # exactly the snapshot named by evidence_hash
    assert src.claims == [ulid(1001)]  # the claim id from the payload, not the task id
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed" and ev["aggregate_type"] == "claim"
    assert ev["aggregate_id"] == ulid(1001)  # aggregate and Kafka key are the claim, not the task
    assert rig.pub.on("ai.results")[0].key == ulid(1001).encode()
    assert ev["event_id"] == event_id("ai.summary_completed", ulid(1))
    assert ev["request_id"] == "req-0001"
    assert ev["payload"] == {
        "task_id": ulid(1),
        "claim_id": ulid(1001),
        "evidence_hash": HASH,
        "summary": SUMMARY,  # 3 items: no count note
        "model": "model-from-config",
        "tokens_in": 300,
        "tokens_out": 90,
    }
    assert rig.engine.budget.spent("summary") == 390
    assert_valid(rig, validator)
    assert rig.kafka.committed() == 1


def test_fr_pl_3_request_separates_instructions_and_data() -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, summary_max_output_tokens=345)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    (req,) = provider.calls
    assert req.task == "summary"
    assert req.instructions == INSTRUCTIONS
    assert req.data == {
        "items": [{"id": it.evidence_id, "stance": it.stance, "text": it.text} for it in ITEMS],
        "item_count": 3,
        "truncated": False,
    }
    for it in ITEMS:
        assert it.text not in req.instructions
    assert req.response_schema == RESPONSE_SCHEMA
    assert req.max_output_tokens == 345


def test_fr_pl_3_evidence_hash_echoed_unchanged_per_task(validator: EventValidator) -> None:
    """Two tasks for different snapshots: each result carries its own hash; ai-service never recomputes it."""
    src = ClaimRecordingSource(evidence={HASH: ITEMS, OTHER_HASH: ITEMS[:2] + [ITEMS[2]]})
    provider = FakeProvider(script=[Reply({"summary": SUMMARY}), Reply({"summary": SUMMARY})])
    rig = rig_for(provider, src, workers=1)
    feed(rig, summary_task(1, HASH), summary_task(2, OTHER_HASH))
    run(run_until(rig, lambda: len(rig.results()) == 2))

    got = {e["payload"]["task_id"]: (e["payload"]["claim_id"], e["payload"]["evidence_hash"]) for e in rig.results()}
    assert got == {ulid(1): (ulid(1001), HASH), ulid(2): (ulid(1002), OTHER_HASH)}
    assert src.calls == [("read", HASH), ("read", OTHER_HASH)]
    assert src.claims == [ulid(1001), ulid(1002)]
    assert_valid(rig, validator)


# ── fewer than 3 items, zero items ─────────────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize("n", [1, 2])
def test_fr_pl_3_fewer_than_3_items_count_stated_in_code(n: int, validator: EventValidator) -> None:
    """The model's text does not mention the count; the code puts the note in front. A maximum-length model answer
    still fits in 300 characters."""
    model_text = "整" * MAX_MODEL_CHARS
    provider = FakeProvider(script=[Reply({"summary": model_text})])
    rig = rig_for(provider, source(ITEMS[:n]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls[0].data["item_count"] == n
    (ev,) = rig.results()
    s = ev["payload"]["summary"]
    assert s == count_note(n) + model_text
    assert f"{n} 条证据" in s and len(s) <= MAX_SUMMARY_CHARS
    assert_valid(rig, validator)


def test_fr_pl_3_three_items_get_no_count_note() -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(ITEMS[:FEW_ITEMS]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    assert rig.results()[0]["payload"]["summary"] == SUMMARY


def test_fr_pl_3_zero_items_fixed_sentence_without_model_call(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source([]), daily_budget_summary=0)  # no call, so even a spent budget does not matter
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == []
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed"
    assert ev["payload"]["summary"] == NO_EVIDENCE_SUMMARY
    assert (ev["payload"]["model"], ev["payload"]["tokens_in"], ev["payload"]["tokens_out"]) == ("", 0, 0)
    assert rig.engine.budget.spent("summary") == 0
    assert_valid(rig, validator)


def test_fr_pl_3_items_without_text_fixed_sentence_without_model_call(validator: EventValidator) -> None:
    items = [EvidenceItem(ulid(3001), "support", ""), EvidenceItem(ulid(3002), "refute", "")]
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(items))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == []
    (ev,) = rig.results()
    assert ev["payload"]["summary"] == no_text_summary(2) and "2 条证据" in ev["payload"]["summary"]
    assert (ev["payload"]["model"], ev["payload"]["tokens_in"], ev["payload"]["tokens_out"]) == ("", 0, 0)
    assert_valid(rig, validator)


# ── E57: model down -> ai.task_failed, DLQ, commit ──────────────────────────────────────────────────────────────────
def test_fr_pl_3_e57_model_down_degrades_to_unavailable(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Fail(), Fail(), Fail(), Fail(), Reply({"summary": SUMMARY})])
    rig = rig_for(provider)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 4 and rig.sleep.delays == [1.0, 5.0, 30.0]  # no fifth call
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"] == {
        "task_id": ulid(1),
        "task": "summary",
        "error_code": "MODEL_UNAVAILABLE",
        "retryable": True,
    }
    (dead,) = rig.pub.on(DLQ)
    assert dead.value == raw(summary_task(1))  # the original message, byte for byte, for make dlq-replay
    assert dict(dead.headers)["x-attempts"] == b"4"
    assert rig.kafka.committed() == 1
    assert_valid(rig, validator)


# ── E58: no route returns a summary ────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_e58_no_route_returns_a_summary(settings: Settings) -> None:
    """Summaries travel only over Kafka; the 403 for users who have not voted is Go's (agent B)."""
    app = create_app(settings, provider=FakeProvider())
    ours = {(r.path, m) for r in app.routes if isinstance(r, APIRoute) for m in r.methods}
    assert ours == {("/healthz", "GET"), ("/readyz", "GET"), ("/v1/judge-same-claim", "POST")}
    assert not any("summar" in getattr(r, "path", "").lower() for r in app.routes)


# ── output check and the single repair call ────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize(
    "bad",
    [
        {},
        {"summary": ""},
        {"summary": "   "},
        {"summary": "长" * (MAX_MODEL_CHARS + 1)},  # over length: never silently cut
        {"summary": ["a", "b"]},
        {"summary": 1},
        {"summary": SUMMARY, "verdict": "true"},
        {"text": SUMMARY},
    ],
    ids=lambda b: json.dumps(b, ensure_ascii=False)[:40],
)
def test_fr_pl_3_invalid_output_repaired_once_with_same_data(bad: dict[str, Any], validator: EventValidator) -> None:
    provider = FakeProvider(
        script=[Reply(bad, tokens_in=100, tokens_out=10), Reply({"summary": SUMMARY}, tokens_in=110, tokens_out=20)]
    )
    rig = rig_for(provider)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    first, repair = provider.calls
    assert first.instructions == INSTRUCTIONS and repair.instructions == REPAIR_INSTRUCTIONS
    assert repair.data == first.data  # same data, the bad output is never echoed back
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed" and ev["payload"]["summary"] == SUMMARY
    assert (ev["payload"]["tokens_in"], ev["payload"]["tokens_out"]) == (210, 30)
    assert rig.engine.budget.spent("summary") == 240
    assert_valid(rig, validator)


def test_fr_pl_3_over_length_twice_is_invalid_output_without_dlq(validator: EventValidator) -> None:
    """281 characters: under the event's 2000 and the PRD's 300, but with the count note it would pass 300."""
    long = {"summary": "长" * (MAX_MODEL_CHARS + 1)}
    provider = FakeProvider(script=[Reply(long), Reply(long), Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(ITEMS[:2]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 2  # one repair attempt, never a third call
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"]["error_code"] == "INVALID_OUTPUT" and ev["payload"]["retryable"] is False
    assert ev["payload"]["task"] == "summary"
    assert rig.pub.on(DLQ) == []
    assert rig.kafka.committed() == 1
    assert_valid(rig, validator)


@pytest.mark.parametrize("n_items", [2, 3], ids=["with-count-note", "without-count-note"])
@pytest.mark.parametrize("blank", ["", "   ", "\n\t　"], ids=["empty", "spaces", "mixed-whitespace"])
def test_fr_pl_3_empty_summary_twice_is_invalid_output_never_published(
    blank: str, n_items: int, validator: EventValidator
) -> None:
    """CI-B-014: an empty or blank summary is never published as `ai.summary_completed` (contract `minLength: 1`);
    after the single repair call it is `INVALID_OUTPUT`, not retryable, no DLQ, offset committed. With 2 items the
    count note would make the text non-empty, with 3 there is no note: both paths are covered."""
    provider = FakeProvider(script=[Reply({"summary": blank}), Reply({"summary": blank}), Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(ITEMS[:n_items]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 2  # one repair attempt, never a third call
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"]["error_code"] == "INVALID_OUTPUT" and ev["payload"]["retryable"] is False
    assert ev["payload"]["task"] == "summary"
    assert not [e for e in rig.results() if e["event_type"] == "ai.summary_completed"]
    assert rig.pub.on(DLQ) == []
    assert rig.kafka.committed() == 1
    assert_valid(rig, validator)


def test_fr_pl_3_contract_rejects_an_empty_summary(validator: EventValidator) -> None:
    """The contract itself now says `minLength: 1` (CI-B-014): an empty summary event would not validate, so even a
    bug that skipped the output check would be caught by the engine's outgoing-event validation (not tested here)."""
    rig = rig_for(FakeProvider(script=[Reply({"summary": SUMMARY})]), source(ITEMS[:2]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed"
    assert validator.errors(ev) == []
    bad = json.loads(json.dumps(ev))
    bad["payload"]["summary"] = ""
    assert any("summary" in e for e in validator.errors(bad)), validator.errors(bad)


def test_fr_pl_3_output_check() -> None:
    assert summary.CHECK.problems({"summary": SUMMARY}) == []
    assert summary.CHECK.problems({"summary": "  "}) == ["summary_not_blank"]
    assert summary.CHECK.problems({"summary": "x" * (MAX_MODEL_CHARS + 1)}) == ["schema:maxLength"]


# ── idempotency, budget ────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_duplicate_task_same_event_id_one_model_call(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider)
    t = summary_task(1)
    feed(rig, t)
    run(run_until(rig, lambda: len(rig.results()) == 1))
    rig.kafka.feed(Msg(raw(t), offset=1))
    run(run_until(rig, lambda: rig.kafka.committed() == 2))

    assert len(provider.calls) == 1
    (a,) = rig.results()  # published once (NFR-MQ); a replay after a process restart reuses this event_id
    assert a["event_id"] == event_id("ai.summary_completed", ulid(1))
    assert_valid(rig, validator)


def test_fr_pl_3_budget_exhausted_no_model_call(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, daily_budget_summary=0, daily_budget_precheck=1_000)  # budgets are per task type
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == []
    (ev,) = rig.results()
    assert ev["payload"] == {
        "task_id": ulid(1),
        "task": "summary",
        "error_code": "BUDGET_EXHAUSTED",
        "retryable": True,
    }
    assert rig.pub.on(DLQ) == []
    assert_valid(rig, validator)


# ── input caps ─────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_evidence_capped_before_the_request() -> None:
    """Per item and in total; an item cut to nothing is left out, `item_count` stays the real count."""
    items = [EvidenceItem(ulid(3000 + i), "support" if i % 2 else "refute", str(i) * 30) for i in range(4)]
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(items), item_max_chars=20, input_max_chars=45)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    (req,) = provider.calls
    assert req.data == {
        "items": [
            {"id": ulid(3000), "stance": "refute", "text": "0" * 20},
            {"id": ulid(3001), "stance": "support", "text": "1" * 20},
            {"id": ulid(3002), "stance": "refute", "text": "2" * 5},
        ],
        "item_count": 4,
        "truncated": True,
    }


# ── content source ─────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_pl_3_evidence_changed_is_input_unavailable_without_model_call(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(changed=frozenset({HASH})))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == []
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is False
    assert rig.pub.on(DLQ) == [] and rig.kafka.committed() == 1
    assert_valid(rig, validator)


def test_fr_pl_3_evidence_source_down_retried_then_input_unavailable(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(outages=4))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == [] and rig.sleep.delays == [1.0, 5.0, 30.0]
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is True
    assert len(rig.pub.on(DLQ)) == 1 and rig.kafka.committed() == 1
    assert_valid(rig, validator)


def test_fr_pl_3_evidence_source_recovers_within_retries() -> None:
    provider = FakeProvider(script=[Reply({"summary": SUMMARY})])
    rig = rig_for(provider, source(outages=2))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert rig.sleep.delays == [1.0, 5.0]
    assert rig.results()[0]["payload"]["summary"] == SUMMARY


def test_fr_pl_3_app_fake_provider_passes_the_handler(validator: EventValidator) -> None:
    """The provider the app builds for YT_AI_PROVIDER=fake answers a valid summary (no INVALID_OUTPUT on the host)."""
    provider = from_settings(Settings(deploy_env="dev"))
    assert isinstance(provider, MaskingProvider) and isinstance(provider.inner, FakeProvider)
    rig = rig_for(cast(FakeProvider, provider))  # the masked app provider; the rig only passes it on
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed"
    want = fake_summary(provider_request(ITEMS))
    assert ev["payload"]["summary"] == want["summary"]  # 3 items: no count note
    assert ev["payload"]["references"] == [{"n": n, "evidence_id": it.evidence_id} for n, it in enumerate(ITEMS, 1)]
    assert "[1]" in ev["payload"]["summary"] and "[3]" in ev["payload"]["summary"]
    assert isinstance(provider.inner, FakeProvider) and provider.inner.calls == []  # the app's instance records none
    assert_valid(rig, validator)


def provider_request(items: list[EvidenceItem]) -> Any:
    from yt_ai.providers import CompletionRequest

    shown = [{"id": i.evidence_id, "stance": i.stance, "text": i.text} for i in items]
    return CompletionRequest(task="summary", instructions="", data={"items": shown})


# ── references (CI-C-008 (9)): checked in code, never trusted ───────────────────────────────────────────────────────
A, B, C = (it.evidence_id for it in ITEMS)
FULL_WIDTH = "甲\uff3b1\uff3d【2】[1]。"  # full-width brackets are text, not markers
FOREIGN = ulid(9999)  # a well-formed id that is not in the snapshot


def refs(*pairs: tuple[int, str]) -> list[dict[str, Any]]:
    return [{"n": n, "evidence_id": i} for n, i in pairs]


@pytest.mark.parametrize(
    ("text", "given", "want_text", "want_refs", "removed"),
    [
        pytest.param("甲[1]。乙[2]。", refs((1, A), (2, B)), "甲[1]。乙[2]。", refs((1, A), (2, B)), 0, id="all-good"),
        pytest.param("甲[1]。乙[2]。", refs((1, A), (2, FOREIGN)), "甲[1]。乙。", refs((1, A)), 2, id="foreign-id"),
        pytest.param("甲[1]。乙[2]。", refs((1, A), (2, "not-a-ulid")), "甲[1]。乙。", refs((1, A)), 2, id="bad-id"),
        pytest.param("甲[1]。乙[2]。", refs((1, A)), "甲[1]。乙。", refs((1, A)), 1, id="marker-without-entry"),
        pytest.param("甲[1]。", refs((1, A), (2, B)), "甲[1]。", refs((1, A)), 1, id="entry-without-marker"),
        pytest.param(
            "甲[1]。乙[2]。", refs((1, A), (1, B), (2, C)), "甲。乙[1]。", refs((1, C)), 3, id="two-entries-one-n"
        ),
        pytest.param(
            "甲[2]。乙[5]。", refs((2, A), (5, B)), "甲[1]。乙[2]。", refs((1, A), (2, B)), 0, id="gap-renumbered"
        ),
        pytest.param("甲[1]。乙[2]。", refs((1, A), (2, A)), "甲[1]。乙[1]。", refs((1, A)), 0, id="same-item-merged"),
        pytest.param("甲[0]。乙[21]。", refs((0, A), (21, B)), "甲。乙。", [], 4, id="out-of-range-n"),
        pytest.param(
            "甲[3]乙[1]。", refs((3, B), (1, A)), "甲[2]乙[1]。", refs((1, A), (2, B)), 0, id="old-order-kept"
        ),
        pytest.param("没有角标。", [], "没有角标。", [], 0, id="no-markers"),
        pytest.param("甲[1][2]。", refs((1, A), (2, A)), "甲[1]。", refs((1, A)), 0, id="adjacent-same-collapsed"),
        pytest.param("甲[1234567]乙[1]。", refs((1, A)), "甲乙[1]。", refs((1, A)), 1, id="long-digits-removed"),
        pytest.param("甲[" + "9" * 5000 + "]。", [], "甲。", [], 1, id="huge-digits-no-int-limit"),
        pytest.param(FULL_WIDTH, refs((1, A)), FULL_WIDTH, refs((1, A)), 0, id="full-width-is-text"),
    ],
)
def test_fr_pl_3_references_checked_in_code(
    text: str, given: list[dict[str, Any]], want_text: str, want_refs: list[dict[str, Any]], removed: int
) -> None:
    got = clean_references(text, given, {A, B, C})
    assert (got.text, got.references, got.removed) == (want_text, want_refs, removed)
    # The published pair always agrees: numbers 1..k, one entry per marker, every marker has an entry.
    ns = [r["n"] for r in got.references]
    assert ns == list(range(1, len(ns) + 1))
    assert {summary.marker_number(m) for m in summary.MARKER.findall(got.text)} == set(ns)
    assert len(got.text) <= len(text)


def test_fr_pl_3_references_published_with_the_summary(validator: EventValidator) -> None:
    out = {"summary": "支持方引用官网通告[1]；反对方指出数字被改动[2]。", "references": refs((1, A), (2, B))}
    rig = rig_for(FakeProvider(script=[Reply(out)]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["payload"]["summary"] == out["summary"]
    assert ev["payload"]["references"] == out["references"]
    assert_valid(rig, validator)


def test_fr_pl_3_references_absent_when_none_survive(validator: EventValidator) -> None:
    """`references` is published only when non-empty; a summary without markers is still a summary."""
    out = {"summary": "支持方引用官网通告[1]。", "references": refs((1, FOREIGN))}
    rig = rig_for(FakeProvider(script=[Reply(out)]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["payload"]["summary"] == "支持方引用官网通告。"
    assert "references" not in ev["payload"]
    assert_valid(rig, validator)


def test_fr_pl_3_references_only_to_items_the_model_was_shown(validator: EventValidator) -> None:
    """An item cut to nothing by the input cap is in the snapshot but was not shown: citing it is removed."""
    items = [EvidenceItem(ulid(3000 + i), "support", str(i) * 30) for i in range(3)]
    out = {"summary": "甲[1]乙[2]。", "references": refs((1, ulid(3000)), (2, ulid(3002)))}
    rig = rig_for(FakeProvider(script=[Reply(out)]), source(items), item_max_chars=20, input_max_chars=40)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["payload"]["summary"] == "甲[1]乙。"
    assert ev["payload"]["references"] == refs((1, ulid(3000)))
    assert_valid(rig, validator)


def test_fr_pl_3_references_with_count_note(validator: EventValidator) -> None:
    """Fewer than 3 items: the count note goes in front and the markers keep their numbers."""
    out = {"summary": "官网通告[1]。", "references": refs((1, A))}
    rig = rig_for(FakeProvider(script=[Reply(out)]), source(ITEMS[:1]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["payload"]["summary"] == count_note(1) + "官网通告[1]。"
    assert ev["payload"]["references"] == refs((1, A))
    assert_valid(rig, validator)


def test_fr_pl_3_only_markers_left_is_invalid_output_never_published(validator: EventValidator) -> None:
    """Text that is empty once the failing markers are gone is no summary: INVALID_OUTPUT, no half result."""
    out = {"summary": "[1][2]", "references": refs((1, FOREIGN), (2, FOREIGN))}
    rig = rig_for(FakeProvider(script=[Reply(out)]))
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"]["error_code"] == "INVALID_OUTPUT"
    assert_valid(rig, validator)


@pytest.mark.parametrize(
    "bad",
    [
        {"summary": "甲[1]。", "references": "1=A"},
        {"summary": "甲[1]。", "references": [{"n": "1", "evidence_id": "x"}]},
        {"summary": "甲[1]。", "references": [{"n": 1, "evidence_id": "x", "why": "y"}]},
        {"summary": "甲[1]。", "references": [{"n": 1, "evidence_id": "x"}] * 21},
    ],
    ids=["not-a-list", "n-not-integer", "extra-key", "too-many"],
)
def test_fr_pl_3_malformed_references_repaired_once(bad: dict[str, Any], validator: EventValidator) -> None:
    good = {"summary": "甲[1]。", "references": refs((1, A))}
    provider = FakeProvider(script=[Reply(bad), Reply(good)])
    rig = rig_for(provider)
    feed(rig, summary_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    assert len(provider.calls) == 2 and provider.calls[1].instructions == REPAIR_INSTRUCTIONS
    (ev,) = rig.results()
    assert ev["payload"]["references"] == refs((1, A))
    assert_valid(rig, validator)


def test_fr_pl_3_removed_references_logged_as_counts_only(caplog: pytest.LogCaptureFixture) -> None:
    out = {"summary": "甲[1]乙[2]。", "references": refs((1, A), (2, FOREIGN))}
    rig = rig_for(FakeProvider(script=[Reply(out)]))
    feed(rig, summary_task(1))
    with caplog.at_level("DEBUG"):
        run(run_until(rig, lambda: len(rig.results()) == 1))
    rec = [r for r in caplog.records if r.getMessage() == "summary references removed"]
    assert len(rec) == 1 and (rec[0].removed, rec[0].kept) == (2, 1)  # type: ignore[attr-defined]
    logged = "\n".join(r.getMessage() + json.dumps(r.__dict__, default=str) for r in caplog.records)
    assert FOREIGN not in logged and "甲" not in logged

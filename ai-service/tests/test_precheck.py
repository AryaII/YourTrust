"""FR-BT-5 part 2: the pre-check handler, its prompts and the output check (docs/phase1-a3-brief.md "Pre-check").

The return counter, the reopen rule and transitions B7-B9b are Go's (agent A); here we prove that ai-service echoes
`round`, keeps no round state, validates the model output and degrades to `ai.task_failed` when it must.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
from datetime import timedelta
from typing import Any

import pytest

from yt_ai.content import FakeContentSource, PrecheckInput
from yt_ai.engine import event_id
from yt_ai.events import EventValidator
from yt_ai.main import HANDLERS
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Fail, Reply
from yt_ai.tasks import precheck
from yt_ai.tasks.common import OutputCheck, cap_texts
from yt_ai.tasks.precheck import INSTRUCTIONS, PROMPT_VERSION, REPAIR_INSTRUCTIONS, RESPONSE_SCHEMA, handle_precheck

from .engine_kit import (
    DLQ,
    FakeClock,
    Msg,
    Rig,
    distinct_precheck_task,
    make_rig,
    precheck_task,
    raw,
    run_until,
    ulid,
)

REQUIREMENTS = "提供 2 个可靠来源，说明发布时间和原始出处。"
SUBMISSION = "来源一：某市政府官网 2026-12-01 通告；来源二：新华社 2026-12-02 报道。两者都写明了原始出处。"
FAIL = {"result": "fail", "reasons": ["只提供了 1 个来源，验收标准要求 2 个。"]}
PASS = {"result": "pass", "reasons": []}

# Snapshot of the prompts (architecture §10.3: regression on each prompt change). Changing a prompt must change
# PROMPT_VERSION and these hashes on purpose, and add a journal line.
PROMPT_SNAPSHOT = {
    "version": "precheck-v1",
    "instructions": "96b9b8a0b6bfcb9765f791ca91530e090a93aea9175b5e2450ede6dce107abdb",
    "repair": "6632779ab736c835c3511d1842cc08e5fbbbd71d1d178891a3d569c981772937",
}


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def content(n: int = 1, requirements: str = REQUIREMENTS, submission: str = SUBMISSION) -> FakeContentSource:
    return FakeContentSource(prechecks={ulid(n): PrecheckInput(requirements, submission)})


def rig_for(provider: FakeProvider, src: FakeContentSource | None = None, **settings: Any) -> Rig:
    return make_rig(
        handlers={"ai.precheck_requested": handle_precheck}, provider=provider, content=src or content(), **settings
    )


def feed(rig: Rig, *tasks: dict[str, Any]) -> None:
    rig.kafka.feed(*(Msg(raw(t), offset=i) for i, t in enumerate(tasks)))


def assert_valid(rig: Rig, validator: EventValidator) -> None:
    for ev in rig.results():
        assert validator.errors(ev) == [], ev
        assert ev["producer"] == "ai-service"


# ── prompts ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_prompt_snapshot() -> None:
    assert PROMPT_VERSION == PROMPT_SNAPSHOT["version"]
    assert hashlib.sha256(INSTRUCTIONS.encode()).hexdigest() == PROMPT_SNAPSHOT["instructions"]
    assert hashlib.sha256(REPAIR_INSTRUCTIONS.encode()).hexdigest() == PROMPT_SNAPSHOT["repair"]


def test_fr_bt_5_prompt_is_provider_neutral_and_never_judges_truth() -> None:
    """No vendor or model name in the prompts (the model is chosen by config) and the truth-judgement ban is there."""
    for text in (INSTRUCTIONS, REPAIR_INSTRUCTIONS):
        low = text.lower()
        for vendor in ("qwen", "claude", "anthropic", "openai", "gpt", "tongyi"):
            assert vendor not in low
    assert "绝不判断被核实的说法本身是真是假" in INSTRUCTIONS
    assert REPAIR_INSTRUCTIONS.startswith(INSTRUCTIONS)


def test_fr_bt_5_handler_is_registered_in_the_app() -> None:
    assert HANDLERS["ai.precheck_requested"] is handle_precheck


# ── happy path ──────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_precheck_pass_published(validator: EventValidator) -> None:
    provider = FakeProvider(model="model-from-config", script=[Reply(PASS, tokens_in=120, tokens_out=8)])
    src = FakeContentSource(prechecks={ulid(2001): PrecheckInput(REQUIREMENTS, SUBMISSION)})
    rig = rig_for(provider, src, clock=FakeClock(step=timedelta(milliseconds=250)))
    feed(rig, distinct_precheck_task(1, round_=2))  # task, bounty and submission ids all differ
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert src.calls == [("read", ulid(2001))]  # read by submission id
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed" and ev["aggregate_type"] == "bounty"
    assert ev["aggregate_id"] == ulid(1001)  # aggregate and Kafka key are the bounty, not the task
    assert rig.pub.on("ai.results")[0].key == ulid(1001).encode()
    assert ev["event_id"] == event_id("ai.precheck_completed", ulid(1))
    p = ev["payload"]
    assert p == {
        "task_id": ulid(1),
        "bounty_id": ulid(1001),
        "submission_id": ulid(2001),
        "round": 2,
        "result": "pass",
        "reasons": [],
        "model": "model-from-config",
        "tokens_in": 120,
        "tokens_out": 8,
        "latency_ms": p["latency_ms"],
    }
    assert p["latency_ms"] > 0  # from the start of the first call to the end of the last (injected clock)
    assert_valid(rig, validator)
    assert rig.kafka.committed() == 1


def test_fr_bt_5_precheck_request_separates_instructions_and_data() -> None:
    provider = FakeProvider(script=[Reply(FAIL)])
    rig = rig_for(provider, precheck_max_output_tokens=321)
    feed(rig, precheck_task(1, round_=1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    (req,) = provider.calls
    assert req.task == "precheck"
    assert req.instructions == INSTRUCTIONS
    assert req.data == {"requirements": REQUIREMENTS, "submission": SUBMISSION, "round": 1, "truncated": False}
    assert REQUIREMENTS not in req.instructions and SUBMISSION not in req.instructions
    assert req.response_schema == RESPONSE_SCHEMA
    assert req.max_output_tokens == 321
    assert rig.results()[0]["payload"]["reasons"] == FAIL["reasons"]


# ── E4 / E61: round is echoed; no round state in ai-service ─────────────────────────────────────────────────────────
def test_fr_bt_5_e4_e61_round_echoed_unchanged_no_round_state(validator: EventValidator) -> None:
    """Rounds 3, 1, 2 arrive out of order for the same submission text; each result echoes its own round, and round 3
    failing is an ordinary `fail` result: the reopen rule (E4, E61) is Go's, not ours."""
    src = FakeContentSource(prechecks={ulid(n): PrecheckInput(REQUIREMENTS, SUBMISSION) for n in (1, 2, 3)})
    provider = FakeProvider(script=[Reply(FAIL), Reply(FAIL), Reply(FAIL)])
    rig = rig_for(provider, src, workers=1)
    rig.kafka.feed(
        Msg(raw(precheck_task(3, round_=3)), offset=0),
        Msg(raw(precheck_task(1, round_=1)), offset=1),
        Msg(raw(precheck_task(2, round_=2)), offset=2),
    )
    run(run_until(rig, lambda: len(rig.results()) == 3))

    rounds = {ev["payload"]["task_id"]: ev["payload"]["round"] for ev in rig.results()}
    assert rounds == {ulid(3): 3, ulid(1): 1, ulid(2): 2}
    assert all(ev["payload"]["result"] == "fail" for ev in rig.results())
    assert [c.data["round"] for c in provider.calls] == [3, 1, 2]
    assert all(c.instructions == INSTRUCTIONS for c in provider.calls)  # the round never changes the prompt
    assert_valid(rig, validator)


# ── E54: model down -> ai.task_failed, DLQ, commit ──────────────────────────────────────────────────────────────────
def test_fr_bt_5_e54_precheck_handler_model_down_degrades_to_manual(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Fail(), Fail(), Fail(), Fail()])
    rig = rig_for(provider)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 4 and rig.sleep.delays == [1.0, 5.0, 30.0]
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"] == {
        "task_id": ulid(1),
        "task": "precheck",
        "error_code": "MODEL_UNAVAILABLE",
        "retryable": True,
    }
    assert len(rig.pub.on(DLQ)) == 1
    assert rig.kafka.committed() == 1
    assert_valid(rig, validator)


# ── output check and the single repair call ────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize(
    "bad",
    [
        {},
        {"result": "fail", "reasons": []},  # code rule: fail needs a reason
        {"result": "pass", "reasons": ["  "]},  # code rule: blank reason
        {"result": "PASS", "reasons": []},
        {"result": "pass"},
        {"result": "pass", "reasons": "ok"},
        {"result": "pass", "reasons": [1]},
        {"result": "pass", "reasons": [], "score": 0.9},
        {"result": "pass", "reasons": ["x" * 301]},
        {"result": "pass", "reasons": ["理由"] * 11},
    ],
    ids=lambda b: json.dumps(b, ensure_ascii=False)[:40],
)
def test_fr_bt_5_invalid_output_repaired_once_with_same_data(bad: dict[str, Any], validator: EventValidator) -> None:
    provider = FakeProvider(
        script=[Reply(bad, tokens_in=100, tokens_out=10), Reply(FAIL, tokens_in=110, tokens_out=20)]
    )
    rig = rig_for(provider)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    first, repair = provider.calls
    assert first.instructions == INSTRUCTIONS and repair.instructions == REPAIR_INSTRUCTIONS
    assert repair.data == first.data  # same data, the bad output is never echoed back
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert ev["payload"]["result"] == "fail" and ev["payload"]["reasons"] == FAIL["reasons"]
    assert (ev["payload"]["tokens_in"], ev["payload"]["tokens_out"]) == (210, 30)  # both calls are counted
    assert rig.engine.budget.spent("precheck") == 240
    assert_valid(rig, validator)


def test_fr_bt_5_invalid_output_twice_is_invalid_output_without_dlq(validator: EventValidator) -> None:
    provider = FakeProvider(script=[Reply({"result": "maybe"}), Reply({"result": "maybe"}), Reply(PASS)])
    rig = rig_for(provider)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 2  # one repair attempt, never a third call
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed"
    assert ev["payload"]["error_code"] == "INVALID_OUTPUT" and ev["payload"]["retryable"] is False
    assert rig.pub.on(DLQ) == []
    assert rig.kafka.committed() == 1
    assert_valid(rig, validator)


def test_fr_bt_5_invalid_output_is_final_duplicate_makes_no_call() -> None:
    provider = FakeProvider(script=[Reply({}), Reply({})])
    rig = rig_for(provider)
    t = precheck_task(1)
    rig.kafka.feed(Msg(raw(t), offset=0))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    rig.kafka.feed(Msg(raw(t), offset=1))
    run(run_until(rig, lambda: len(rig.results()) == 2))

    assert len(provider.calls) == 2
    a, b = rig.results()
    assert a == b


def test_fr_bt_5_repair_call_blocked_by_budget_is_budget_exhausted() -> None:
    provider = FakeProvider(script=[Reply({}, tokens_in=60, tokens_out=40)])
    rig = rig_for(provider, daily_budget_precheck=100)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert len(provider.calls) == 1
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "BUDGET_EXHAUSTED"


def test_fr_bt_5_output_check_reports_names_only() -> None:
    check = OutputCheck(RESPONSE_SCHEMA, {"never": lambda o: False})
    secret = "INJECTED-TEXT"
    probs = check.problems({"result": secret, "reasons": [secret], "x": secret})
    assert probs and all(secret not in p for p in probs)
    assert check.problems(["not", "a", "dict"]) == ["not_an_object"]
    assert check.problems(PASS) == ["never"]
    assert precheck.CHECK.problems(PASS) == []
    assert precheck.CHECK.problems(FAIL) == []


# ── input caps ─────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_cap_texts_per_item_and_total() -> None:
    assert cap_texts(["abc", "de"], 5, 10) == (["abc", "de"], False)
    assert cap_texts(["abcdefgh", "xyz"], 5, 10) == (["abcde", "xyz"], True)
    assert cap_texts(["abcde", "fghij", "klmno"], 5, 12) == (["abcde", "fghij", "kl"], True)
    assert cap_texts(["abcde", "fghij", "k"], 5, 10) == (["abcde", "fghij", ""], True)
    assert cap_texts(["汉字汉字汉字"], 4, 10) == (["汉字汉字"], True)  # code points, not bytes


def test_fr_bt_5_precheck_input_is_capped_before_the_request() -> None:
    provider = FakeProvider(script=[Reply(PASS)])
    src = content(requirements="要" * 30, submission="交" * 30)
    rig = rig_for(provider, src, item_max_chars=20, input_max_chars=25)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    (req,) = provider.calls
    assert req.data["requirements"] == "要" * 20
    assert req.data["submission"] == "交" * 5
    assert req.data["truncated"] is True


# ── content source ─────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_precheck_content_changed_is_input_unavailable_without_model_call() -> None:
    provider = FakeProvider(script=[Reply(PASS)])
    rig = rig_for(provider, FakeContentSource())  # unknown submission -> ContentChanged
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    assert provider.calls == []
    (ev,) = rig.results()
    assert ev["payload"]["error_code"] == "INPUT_UNAVAILABLE" and ev["payload"]["retryable"] is False

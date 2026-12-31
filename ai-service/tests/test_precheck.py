"""FR-BT-5 part 2: the pre-check handler, its prompts and the output check (docs/phase1-a3-brief.md "Pre-check").

The return counter, the reopen rule and transitions B7-B9b are Go's (agent A); here we prove that ai-service echoes
`round`, keeps no round state, validates the model output and degrades to `ai.task_failed` when it must.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
from datetime import timedelta
from typing import Any, cast

import pytest

from yt_ai.config import Settings
from yt_ai.content import FakeContentSource, PrecheckInput, PrecheckItem
from yt_ai.engine import event_id
from yt_ai.events import EventValidator
from yt_ai.main import HANDLERS
from yt_ai.providers import FakeProvider, MaskingProvider, from_settings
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
    simple_input,
    ulid,
)

REQUIREMENTS = "提供 2 个可靠来源，说明发布时间和原始出处。"
SUBMISSION = "来源一：某市政府官网 2026-12-01 通告；来源二：新华社 2026-12-02 报道。两者都写明了原始出处。"
FAIL = {"result": "fail", "reasons": ["只提供了 1 个来源，验收标准要求 2 个。"]}
PASS = {"result": "pass", "reasons": []}

# Snapshot of the prompts (architecture §10.3: regression on each prompt change). Changing a prompt must change
# PROMPT_VERSION and these hashes on purpose, and add a journal line.
PROMPT_SNAPSHOT = {
    # v2: items/note/source_url/material_count from api/internal.openapi.yaml; v3: a link written in the body counts
    # as a link given, an empty source_url alone is no reason to fail (owner brief 2026-12-31 (3) item 3, CI-O-015 (1))
    "version": "precheck-v3",
    "instructions": "294209b20af5baf76b486edaadfab790afd24dee1042cd74f05d16ba389741a0",
    "repair": "959a492ba90ad7e0080527ba929b1c8307b599c83cfec69da6139d9e789dd4cc",
}


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def content(n: int = 1, requirements: str = REQUIREMENTS, submission: str = SUBMISSION) -> FakeContentSource:
    return FakeContentSource(prechecks={ulid(n): simple_input(requirements, submission)})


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


def test_fr_bt_5_prompt_a_link_in_the_body_counts() -> None:
    """precheck-v3 (CI-O-015 (1)): a link written in the body is a link given; an empty source_url alone never fails."""
    assert "链接写在 body 里也算已经给出链接" in INSTRUCTIONS
    assert "source_url 为空本身不是判定不合格的理由" in INSTRUCTIONS
    assert REPAIR_INSTRUCTIONS.startswith(INSTRUCTIONS)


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
    src = FakeContentSource(prechecks={ulid(2001): simple_input(REQUIREMENTS, SUBMISSION)})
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
    assert req.data == {
        "requirements": REQUIREMENTS,
        "items": [{"no": 1, "stance": "support", "body": SUBMISSION, "source_url": None, "material_count": 0}],
        "note": None,
        "round": 1,
        "truncated": False,
    }
    assert REQUIREMENTS not in req.instructions and SUBMISSION not in req.instructions
    assert req.response_schema == RESPONSE_SCHEMA
    assert req.max_output_tokens == 321
    assert rig.results()[0]["payload"]["reasons"] == FAIL["reasons"]


# ── E4 / E61: round is echoed; no round state in ai-service ─────────────────────────────────────────────────────────
def test_fr_bt_5_e4_e61_round_echoed_unchanged_no_round_state(validator: EventValidator) -> None:
    """Rounds 3, 1, 2 arrive out of order for the same submission text; each result echoes its own round, and round 3
    failing is an ordinary `fail` result: the reopen rule (E4, E61) is Go's, not ours."""
    src = FakeContentSource(prechecks={ulid(n): simple_input(REQUIREMENTS, SUBMISSION) for n in (1, 2, 3)})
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
    run(run_until(rig, lambda: rig.kafka.committed() == 2))

    assert len(provider.calls) == 2  # the first call and its one repair call, none for the duplicate
    (ev,) = rig.results()  # the outcome is published once (NFR-MQ: one result per task)
    assert ev["payload"]["error_code"] == "INVALID_OUTPUT"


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
    assert req.data["items"][0]["body"] == "交" * 5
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


def test_fr_bt_5_precheck_request_carries_every_field_of_the_internal_api() -> None:
    """Items keep the taker's order and their stance, source URL and material count; the note is data too."""
    inp = PrecheckInput(
        ulid(1),
        ulid(1),
        2,
        REQUIREMENTS,
        (
            PrecheckItem("support", "官网通告原文。", "https://example.gov/notice", 2),
            PrecheckItem("refute", "转载文章改动了数字。", None, 0),
        ),
        "第二个来源的截图在附件里。",
    )
    provider = FakeProvider(script=[Reply(PASS)])
    rig = rig_for(provider, FakeContentSource(prechecks={ulid(1): inp}))
    feed(rig, precheck_task(1, round_=3))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    (req,) = provider.calls
    assert req.data == {
        "requirements": REQUIREMENTS,
        "items": [
            {
                "no": 1,
                "stance": "support",
                "body": "官网通告原文。",
                "source_url": "https://example.gov/notice",
                "material_count": 2,
            },
            {"no": 2, "stance": "refute", "body": "转载文章改动了数字。", "source_url": None, "material_count": 0},
        ],
        "note": "第二个来源的截图在附件里。",
        "round": 3,  # the task's round is echoed; the input's `seq` (2 here) is not used
        "truncated": False,
    }
    assert rig.results()[0]["payload"]["round"] == 3
    for text in ("官网通告原文", "转载文章", "截图在附件", "example.gov"):
        assert text not in req.instructions


def test_fr_bt_5_precheck_caps_cut_note_and_urls_before_bodies() -> None:
    """Priority under the total cap: requirements, then bodies, then the note, then the URLs. A body cut to nothing
    keeps its item (the count matters for completeness)."""
    inp = PrecheckInput(
        ulid(1),
        ulid(1),
        1,
        "要" * 10,
        (PrecheckItem("support", "甲" * 10, "u" * 10, 1), PrecheckItem("refute", "乙" * 10, "v" * 10, 0)),
        "注" * 10,
    )
    provider = FakeProvider(script=[Reply(PASS), Reply(PASS)])
    rig = rig_for(provider, FakeContentSource(prechecks={ulid(1): inp}), item_max_chars=10, input_max_chars=35)
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))

    d = provider.calls[0].data
    assert d["requirements"] == "要" * 10
    assert [i["body"] for i in d["items"]] == ["甲" * 10, "乙" * 10]
    assert d["note"] == "注" * 5
    assert [i["source_url"] for i in d["items"]] == ["", ""]  # cut to nothing, but still a string: it was given
    assert [i["material_count"] for i in d["items"]] == [1, 0]
    assert d["truncated"] is True

    inp2 = PrecheckInput(ulid(2), ulid(2), 1, "要" * 10, (PrecheckItem("support", "甲" * 10),))
    rig2 = rig_for(provider, FakeContentSource(prechecks={ulid(2): inp2}), item_max_chars=10, input_max_chars=15)
    feed(rig2, precheck_task(2))
    run(run_until(rig2, lambda: len(rig2.results()) == 1))
    d2 = provider.calls[1].data
    assert d2["items"] == [{"no": 1, "stance": "support", "body": "甲" * 5, "source_url": None, "material_count": 0}]
    assert d2["note"] is None


def test_fr_bt_5_app_fake_provider_passes_the_handler(validator: EventValidator) -> None:
    """With YT_ENV=dev the provider the app builds for YT_AI_PROVIDER=fake answers a valid pre-check, so the
    end-to-end chain on the host reaches B9 (pass) and not the B9b fallback of INVALID_OUTPUT."""
    provider = from_settings(Settings(deploy_env="dev"))
    assert isinstance(provider, MaskingProvider) and isinstance(provider.inner, FakeProvider)
    rig = rig_for(cast(FakeProvider, provider))  # the masked app provider; the rig only passes it on
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert ev["payload"]["result"] == "pass" and ev["payload"]["reasons"] == []
    assert isinstance(provider.inner, FakeProvider) and provider.inner.calls == []  # the app's instance records none
    assert_valid(rig, validator)


@pytest.mark.parametrize("deploy_env", ["prod", "", "Dev", "staging"])
def test_fr_bt_5_app_fake_provider_outside_dev_fails_closed(deploy_env: str, validator: EventValidator) -> None:
    """A deploy that forgets YT_AI_PROVIDER must not pass every pre-check: outside YT_ENV=dev|ci the fake fits no
    output schema, so the task fails INVALID_OUTPUT (Go degrades to manual, B9b)."""
    provider = from_settings(Settings(deploy_env=deploy_env))
    assert isinstance(provider, MaskingProvider) and isinstance(provider.inner, FakeProvider)
    rig = rig_for(cast(FakeProvider, provider))  # the masked app provider; the rig only passes it on
    feed(rig, precheck_task(1))
    run(run_until(rig, lambda: len(rig.results()) == 1))
    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed" and ev["payload"]["error_code"] == "INVALID_OUTPUT"
    assert_valid(rig, validator)

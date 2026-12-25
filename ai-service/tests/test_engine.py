"""FR-BT-5 part 1: the ai.tasks -> ai.results task engine (docs/phase1-a3-brief.md, behaviour items 1-8)."""

from __future__ import annotations

import asyncio
import copy
import json
import logging
import uuid
from datetime import UTC, datetime, timedelta
from typing import Any

import pytest

from yt_ai.budget import BudgetGuard
from yt_ai.content import FakeContentSource
from yt_ai.engine import EVENT_ID_NAMESPACE, Result, Task, TaskContext, Watermark, event_id
from yt_ai.errors import TaskFailed
from yt_ai.events import EventValidator
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Fail, Reply, Wait
from yt_ai.publisher import MemoryPublisher

from .engine_kit import (
    DLQ,
    PASS,
    RESULTS,
    TASKS,
    TP,
    FakeClock,
    Msg,
    Rig,
    StubPrecheck,
    make_rig,
    precheck_task,
    raw,
    run_until,
    simple_input,
    ulid,
    until,
)


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def assert_contract(rig: Rig, validator: EventValidator) -> None:
    """Every message on ai.results validates and carries producer=ai-service, key=aggregate_id and the headers."""
    for m in rig.pub.on(RESULTS):
        ev = json.loads(m.value or b"")
        assert validator.errors(ev) == [], ev["event_type"]
        assert ev["producer"] == "ai-service"
        assert m.key == ev["aggregate_id"].encode()
        h = dict(m.headers)
        assert h["event-type"] == ev["event_type"].encode() and h["event-version"] == b"1"
        if ev["request_id"]:
            assert h["x-request-id"] == ev["request_id"].encode()


def failed(rig: Rig) -> list[dict[str, Any]]:
    return [e for e in rig.results() if e["event_type"] == "ai.task_failed"]


# ── happy path, envelope, idempotency ─────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_valid_task_publishes_one_result_then_commits(validator: EventValidator) -> None:
    rig = make_rig()
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    [ev] = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert ev["event_id"] == str(uuid.uuid5(EVENT_ID_NAMESPACE, f"ai.precheck_completed:{ulid(1)}"))
    assert ev["aggregate_type"] == "bounty" and ev["aggregate_id"] == ulid(1)
    assert ev["request_id"] == "req-0001" and ev["occurred_at"] == "2026-12-21T08:30:00.000Z"
    assert ev["payload"]["result"] == "pass" and ev["payload"]["model"] == "fake-1"
    assert rig.kafka.committed() == 1  # Kafka commits "next offset to read"
    assert len(rig.provider.calls) == 1
    assert rig.kafka.started and rig.kafka.stopped and rig.pub.started and rig.pub.stopped
    assert_contract(rig, validator)


def test_fr_bt_5_missing_request_id_gives_null_and_no_header(validator: EventValidator) -> None:
    rig = make_rig()
    rig.kafka.feed(Msg(raw(precheck_task(1, request_id=None)), 0, headers=()))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert rig.results()[0]["request_id"] is None
    assert "x-request-id" not in dict(rig.pub.sent[0].headers)
    assert_contract(rig, validator)


def test_fr_bt_5_duplicate_delivery_one_model_call_same_event_id(validator: EventValidator) -> None:
    rig = make_rig()
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 1))
    run(run_until(rig, lambda: rig.kafka.committed() == 2))
    assert len(rig.pub.on(RESULTS)) == 1  # the duplicate publishes nothing: the result was acknowledged before
    assert len(rig.provider.calls) == 1
    assert rig.engine.counts["duplicate"] == 1
    assert rig.kafka.committed() == 2
    assert_contract(rig, validator)


def test_fr_bt_5_concurrent_duplicates_one_model_call() -> None:
    gate = asyncio.Event()
    rig = make_rig(provider=FakeProvider(script=[Wait(gate, Reply(PASS))]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(1)), 1))

    async def go() -> None:
        async def release() -> None:
            await until(lambda: len(rig.provider.calls) >= 1)
            await asyncio.sleep(0.01)  # the duplicate is waiting on the first by now
            gate.set()

        await asyncio.gather(run_until(rig, lambda: rig.kafka.committed() == 2), release())

    run(go())
    assert len(rig.pub.on(RESULTS)) == 1 and len(rig.provider.calls) == 1
    assert rig.kafka.committed() == 2


def test_fr_bt_5_replay_after_restart_same_event_id() -> None:
    """The in-process cache is lost on restart: the model is called again, but the event_id is the same."""
    first, second = make_rig(), make_rig()
    for rig in (first, second):
        rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
        run(run_until(rig, lambda r=rig: len(r.pub.sent) == 1))  # type: ignore[misc]
    assert first.results()[0]["event_id"] == second.results()[0]["event_id"]
    assert event_id("ai.precheck_completed", ulid(1)) != event_id("ai.task_failed", ulid(1))


# ── commit watermark ──────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_out_of_order_completion_does_not_commit_past_gap() -> None:
    gate0 = asyncio.Event()
    stub = StubPrecheck(gates={ulid(1): gate0})
    rig = make_rig(handlers={"ai.precheck_requested": stub})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(2)), 1))

    async def go() -> None:
        async def check_then_release() -> None:
            await until(lambda: len(rig.pub.sent) >= 1)  # offset 1 finishes first
            await asyncio.sleep(0.01)  # several loop turns with a commit attempt each
            assert rig.results()[0]["payload"]["submission_id"] == ulid(2)
            assert rig.kafka.committed() is None  # N=0 not done -> nothing past N-1 committed
            gate0.set()

        await asyncio.gather(run_until(rig, lambda: len(rig.pub.sent) == 2), check_then_release())

    run(go())
    assert rig.kafka.committed() == 2


def test_fr_bt_5_watermark_per_partition_and_revoke() -> None:
    wm = Watermark()
    a, b = TP(TASKS, 0), TP(TASKS, 1)
    pa = wm.add(a, 10)
    wm.add(a, 11)
    wm.add(a, 12)
    pb = wm.add(b, 7)
    Watermark.done(pa, 12)
    Watermark.done(pa, 10)
    assert wm.committable() == {a: 11}  # 11 still open
    Watermark.done(pb, 7)
    assert wm.committable() == {a: 11, b: 8}
    wm.committed({a: 11, b: 8})
    assert wm.committable() == {}
    wm.forget({a})
    fresh = wm.add(a, 11)  # partition re-assigned: offset 11 fetched again
    Watermark.done(pa, 11)  # a late completion from the old assignment must not touch the new one
    assert wm.committable() == {}
    Watermark.done(fresh, 11)
    assert wm.committable() == {a: 12}


def test_fr_bt_5_revoked_partitions_are_committed_then_forgotten() -> None:
    rig = make_rig()
    rig.kafka.fail_commit = True  # the loop's own commits fail, so the done offset is still pending at revoke
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0, partition=1))
    p1 = TP(TASKS, 1)

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.run(stop))
        await until(lambda: len(rig.pub.sent) >= 1)
        await asyncio.sleep(0.005)
        assert rig.kafka.commits == [] and rig.engine._wm.committable() == {p1: 1}
        rig.kafka.fail_commit = False
        assert rig.kafka.on_revoked is not None
        await rig.kafka.on_revoked({p1})
        assert rig.kafka.commits == [{p1: 1}]
        assert rig.engine._wm.committable() == {}  # forgotten: no later commit for a partition we no longer own
        stop.set()
        await t

    run(go())
    assert rig.kafka.commits == [{p1: 1}]


def test_fr_bt_5_commit_failure_is_retried_on_next_loop() -> None:
    rig = make_rig()
    rig.kafka.fail_commit = True
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))

    async def go() -> None:
        async def heal() -> None:
            await until(lambda: len(rig.pub.sent) >= 1)
            await asyncio.sleep(0.005)
            assert rig.kafka.commits == []
            rig.kafka.fail_commit = False

        await asyncio.gather(run_until(rig, lambda: rig.kafka.committed() == 1), heal())

    run(go())
    assert rig.kafka.committed() == 1


# ── retry, timeout, DLQ (E54) ─────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_e54_model_down_degrades_to_manual(validator: EventValidator) -> None:
    """Model down: 3 retries at 1 s, 5 s, 30 s (fake sleep), then one ai.task_failed MODEL_UNAVAILABLE and one DLQ
    message, offset committed, no further calls. The Go side then skips the pre-check (E54)."""
    rig = make_rig(provider=FakeProvider(script=[Fail()] * 4))
    msg = Msg(raw(precheck_task(1)), 0)
    rig.kafka.feed(msg)
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert len(rig.provider.calls) == 4
    assert rig.sleep.delays == [1.0, 5.0, 30.0]
    [ev] = failed(rig)
    assert ev["payload"] == {
        "task_id": ulid(1),
        "task": "precheck",
        "error_code": "MODEL_UNAVAILABLE",
        "retryable": True,
    }
    assert ev["aggregate_type"] == "ai_task" and ev["aggregate_id"] == ulid(1)
    [dead] = rig.dlq()
    assert (dead.key, dead.value) == (msg.key, msg.value)  # byte for byte: make dlq-replay copies key and value back
    h = dict(dead.headers)
    assert h["x-error"] == b"model_unavailable" and h["x-attempts"] == b"4"
    assert h["x-original-topic"] == TASKS.encode() and h["x-original-offset"] == b"0"
    assert h["x-request-id"] == b"req-0001"  # the original headers are kept
    assert rig.kafka.committed() == 1
    assert_contract(rig, validator)


def test_fr_bt_5_e54_replayed_dlq_message_is_processed_again() -> None:
    """A retryable failure is not cached, so `make dlq-replay` gets a fresh attempt (and then a result)."""
    rig = make_rig(provider=FakeProvider(canned={"precheck": PASS}, script=[Fail()] * 4))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    replay = rig.dlq()[0]
    rig.kafka.feed(Msg(replay.value, 1, key=replay.key, headers=()))
    run(run_until(rig, lambda: len(rig.pub.sent) == 3))
    assert rig.results()[-1]["event_type"] == "ai.precheck_completed"
    assert len(rig.provider.calls) == 5


def test_fr_bt_5_e54_model_call_past_the_limit_counts() -> None:
    """Our own per-call limit passing after the request was sent counts (rule 3, CI-D-006 (3)): a slow call that
    answers in time on a retry gives the result after one counted wait; one that never does ends as E54."""
    never = asyncio.Event()
    rig = make_rig(
        provider=FakeProvider(script=[Wait(never), Reply(PASS)]),
        call_grace_s=0.0,
        call_timeout_s=0.01,
        retry_delays_s=[1.0],
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert rig.results()[0]["event_type"] == "ai.precheck_completed"
    assert len(rig.provider.calls) == 2 and rig.sleep.delays == [1.0] and rig.dlq() == []

    never = asyncio.Event()  # an Event binds to the loop of the first asyncio.run that waits on it
    rig = make_rig(
        provider=FakeProvider(script=[Wait(never)] * 2), call_grace_s=0.0, call_timeout_s=0.01, retry_delays_s=[1.0]
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert failed(rig)[0]["payload"]["error_code"] == "MODEL_UNAVAILABLE"
    assert len(rig.provider.calls) == 2 and rig.sleep.delays == [1.0] and len(rig.dlq()) == 1


def test_fr_bt_5_transient_failure_then_success() -> None:
    rig = make_rig(provider=FakeProvider(script=[Fail(), Reply(PASS, tokens_in=7, tokens_out=3)]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    [ev] = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert (ev["payload"]["tokens_in"], ev["payload"]["tokens_out"]) == (7, 3)
    assert rig.sleep.delays == [1.0] and rig.dlq() == []


def test_fr_bt_5_call_uses_configured_timeout_and_latency_from_clock() -> None:
    rig = make_rig(clock=FakeClock(step=timedelta(milliseconds=250)), call_timeout_s=3.5)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert rig.provider.calls[0].timeout_s == 3.5
    assert rig.provider.calls[0].max_output_tokens == 512
    assert rig.results()[0]["payload"]["latency_ms"] == 250  # start and end of the one call, one clock step apart


# ── content source ────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_content_outage_retried_then_input_unavailable_dlq() -> None:
    rig = make_rig(
        handlers={"ai.precheck_requested": StubPrecheck(read_content=True)}, content=FakeContentSource(outages=9)
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert failed(rig)[0]["payload"]["error_code"] == "INPUT_UNAVAILABLE"
    assert failed(rig)[0]["payload"]["retryable"] is True
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and len(rig.dlq()) == 1
    assert rig.provider.calls == []


def test_fr_bt_5_content_changed_not_retried_no_dlq() -> None:
    rig = make_rig(handlers={"ai.precheck_requested": StubPrecheck(read_content=True)}, content=FakeContentSource())
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))  # unknown submission -> ContentChanged
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert failed(rig)[0]["payload"] == {
        "task_id": ulid(1),
        "task": "precheck",
        "error_code": "INPUT_UNAVAILABLE",
        "retryable": False,
    }
    assert rig.sleep.delays == [] and rig.dlq() == [] and rig.provider.calls == []


def test_fr_bt_5_content_outage_then_recovery() -> None:
    src = FakeContentSource(prechecks={ulid(1): simple_input("req", "sub")}, outages=1)
    rig = make_rig(handlers={"ai.precheck_requested": StubPrecheck(read_content=True)}, content=src)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert rig.results()[0]["event_type"] == "ai.precheck_completed"
    assert rig.provider.calls[0].data["submission"] == "sub" and rig.sleep.delays == [1.0]


# ── budget ────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_budget_exhausted_no_model_call(validator: EventValidator) -> None:
    """M3 exit criterion 3: at or above the day's budget no call is made and BUDGET_EXHAUSTED is published."""
    rig = make_rig(daily_budget_precheck=20)
    rig.engine.budget.add("precheck", 20)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    assert rig.provider.calls == []
    assert failed(rig)[0]["payload"]["error_code"] == "BUDGET_EXHAUSTED"
    assert failed(rig)[0]["payload"]["retryable"] is True
    assert rig.dlq() == [] and rig.kafka.committed() == 1
    assert_contract(rig, validator)


def test_fr_bt_5_budget_counts_tokens_of_every_call() -> None:
    rig = make_rig(
        provider=FakeProvider(script=[Reply(PASS, tokens_in=8, tokens_out=4), Reply(PASS, tokens_in=8, tokens_out=4)]),
        daily_budget_precheck=12,
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(2)), 1))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    kinds = sorted(e["event_type"] for e in rig.results())
    assert kinds == ["ai.precheck_completed", "ai.task_failed"]  # 12 of 12 spent after the first call
    assert len(rig.provider.calls) == 1 and rig.engine.budget.spent("precheck") == 12


def test_fr_bt_5_budget_resets_on_the_beijing_day() -> None:
    clock = FakeClock(start=datetime(2026, 12, 21, 15, 59, tzinfo=UTC))  # 23:59 in Asia/Shanghai
    g = BudgetGuard({"precheck": 100, "summary": 5}, clock)
    g.add("precheck", 100)
    with pytest.raises(TaskFailed) as e:
        g.check("precheck")
    assert e.value.code == "BUDGET_EXHAUSTED"
    g.check("summary")  # budgets are per task type
    clock.now = datetime(2026, 12, 21, 16, 0, tzinfo=UTC)  # 00:00 next Beijing day
    g.check("precheck")
    assert g.spent("precheck") == 0


# ── invalid input, unsupported tasks, our own bugs ────────────────────────────────────────────────────────────────
def test_fr_bt_5_invalid_message_goes_to_dlq_without_retry(domain_examples: dict[str, Any]) -> None:
    schema_bad = precheck_task(1)
    schema_bad["payload"]["round"] = 4
    garbage = [None, b"junk", b"[1]", raw(schema_bad), raw(domain_examples["bounty.published"])]
    rig = make_rig()
    rig.kafka.feed(*[Msg(v, i) for i, v in enumerate(garbage)])
    run(run_until(rig, lambda: len(rig.pub.sent) == len(garbage)))
    assert rig.pub.on(RESULTS) == []
    assert [m.value for m in rig.dlq()] == garbage
    assert [dict(m.headers)["x-error"] for m in rig.dlq()] == [
        b"empty",
        b"not_json",
        b"not_object",
        b"schema",
        b"wrong_topic",
    ]
    assert all(dict(m.headers)["x-attempts"] == b"1" for m in rig.dlq())  # permanent: one run, no retry
    assert rig.provider.calls == [] and rig.sleep.delays == []
    assert rig.kafka.committed() == len(garbage)


@pytest.mark.parametrize("event_type", ["ai.verify_requested", "ai.screen_requested", "ai.summary_requested"])
def test_fr_bt_5_unsupported_task_is_failed_not_dropped(
    event_type: str, domain_examples: dict[str, Any], validator: EventValidator
) -> None:
    rig = make_rig()  # only the pre-check stub is registered
    rig.kafka.feed(Msg(raw(domain_examples[event_type]), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 1))
    [ev] = failed(rig)
    assert ev["payload"]["error_code"] == "UNSUPPORTED_TASK" and ev["payload"]["retryable"] is False
    assert ev["payload"]["task"] == event_type.split(".")[1].removesuffix("_requested")
    assert rig.dlq() == [] and rig.provider.calls == [] and rig.kafka.committed() == 1
    assert_contract(rig, validator)


def test_fr_bt_5_own_invalid_event_is_internal_and_not_published(validator: EventValidator) -> None:
    """A model output with an extra key makes our own result invalid: INTERNAL + DLQ; the bad event is never sent."""
    rig = make_rig(provider=FakeProvider(script=[Reply({"result": "pass", "reasons": [], "injected": "x"})]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert [e["event_type"] for e in rig.results()] == ["ai.task_failed"]
    assert failed(rig)[0]["payload"]["error_code"] == "INTERNAL"
    assert dict(rig.dlq()[0].headers)["x-error"] == b"own_event_invalid"
    assert b"injected" not in b"".join(m.value or b"" for m in rig.pub.on(RESULTS))
    assert_contract(rig, validator)


@pytest.mark.parametrize("output", [{}, {"result": 1, "reasons": "no"}, {"result": "maybe", "reasons": []}])
def test_fr_bt_5_wrong_shaped_output_never_published(output: dict[str, Any], validator: EventValidator) -> None:
    rig = make_rig(provider=FakeProvider(script=[Reply(output)]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert [e["event_type"] for e in rig.results()] == ["ai.task_failed"]
    assert_contract(rig, validator)


def test_fr_bt_5_handler_bug_is_internal_and_not_logged(caplog: pytest.LogCaptureFixture) -> None:
    async def buggy(task: Task, ctx: TaskContext) -> Result:
        raise ValueError("untrusted submission text 秘密")

    rig = make_rig(handlers={"ai.precheck_requested": buggy})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    with caplog.at_level(logging.DEBUG):
        run(run_until(rig, lambda: len(rig.pub.sent) == 2))
    assert failed(rig)[0]["payload"]["error_code"] == "INTERNAL"
    assert "untrusted submission text" not in caplog.text and "秘密" not in caplog.text
    assert any(getattr(r, "error_type", None) == "ValueError" for r in caplog.records)


def test_fr_bt_5_handlers_for_unknown_task_types_are_rejected() -> None:
    with pytest.raises(ValueError):
        make_rig(handlers={"ai.unknown_requested": StubPrecheck()})


# ── pool, shutdown, broker failure ────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_5_bounded_pool_never_exceeds_workers() -> None:
    gates = {ulid(n): asyncio.Event() for n in range(1, 6)}
    stub = StubPrecheck(gates=gates)
    rig = make_rig(handlers={"ai.precheck_requested": stub}, workers=2)
    rig.kafka.feed(*[Msg(raw(precheck_task(n)), n - 1) for n in range(1, 6)])

    async def go() -> None:
        async def release() -> None:
            await until(lambda: len(stub.seen) >= 2)
            await asyncio.sleep(0.01)
            assert stub.active == 2 and len(rig.kafka.queue) == 3  # pool full: nothing more fetched
            for g in gates.values():
                g.set()

        await asyncio.gather(run_until(rig, lambda: len(rig.pub.sent) == 5), release())

    run(go())
    assert stub.max_active == 2
    assert all(n is not None and 1 <= n <= 2 for n in rig.kafka.max_records_seen)
    assert rig.kafka.committed() == 5


def test_fr_bt_5_shutdown_waits_for_in_flight_then_commits() -> None:
    gate = asyncio.Event()
    rig = make_rig(handlers={"ai.precheck_requested": StubPrecheck(gates={ulid(1): gate})})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.run(stop))
        await until(lambda: bool(rig.engine._inflight))
        stop.set()  # shutdown starts while the task is in flight
        await asyncio.sleep(0.01)
        assert not t.done() and rig.engine.running is False
        gate.set()
        await t

    run(go())
    assert len(rig.results()) == 1 and rig.kafka.committed() == 1
    assert rig.kafka.stopped and rig.pub.stopped


def test_fr_bt_5_shutdown_cancels_after_drain_timeout_without_commit() -> None:
    never = asyncio.Event()
    rig = make_rig(handlers={"ai.precheck_requested": StubPrecheck(gates={ulid(1): never})}, drain_timeout_s=0.02)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.run(stop))
        await until(lambda: bool(rig.engine._inflight))
        stop.set()
        await t

    run(go())
    assert rig.pub.sent == [] and rig.kafka.committed() is None  # delivered again after the restart
    assert rig.kafka.stopped and rig.pub.stopped


def test_nfr_mq_publish_error_that_counts_dead_letters_the_original() -> None:
    """The broker refuses the result (not an outage, e.g. too large): 3 counted retries, then the original goes to
    the DLQ with x-error and x-attempts, and only after that ack is the offset committed."""
    rig = make_rig(pub=MemoryPublisher(fail_on=frozenset({RESULTS})))
    msg = Msg(raw(precheck_task(1)), 0)
    rig.kafka.feed(msg)
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.pub.on(RESULTS) == [] and rig.pub.attempts == 5  # 4 tries of the result, 1 dead letter
    [dead] = rig.dlq()
    assert (dead.key, dead.value) == (msg.key, msg.value)
    h = dict(dead.headers)
    assert (h["x-error"], h["x-attempts"]) == (b"publish_failed", b"4")
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and len(rig.provider.calls) == 1


def test_fr_bt_5_publish_failure_stops_engine_without_commit() -> None:
    """Neither the result nor the dead letter is acknowledged (errors that count): stop, commit nothing."""
    rig = make_rig(pub=MemoryPublisher(fail_on=frozenset({RESULTS, DLQ})))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(2)), 1))

    async def go() -> None:
        stop = asyncio.Event()
        await asyncio.wait_for(rig.engine.run(stop), 3)  # returns by itself: fatal

    run(go())
    assert rig.engine.fatal == "publish failed: PublishError"
    assert rig.kafka.committed() is None and rig.engine.running is False


def test_fr_bt_5_dlq_publish_failure_also_stops_without_commit() -> None:
    rig = make_rig(pub=MemoryPublisher(fail_on=frozenset({DLQ})))
    rig.kafka.feed(Msg(b"junk", 0))
    run(asyncio.wait_for(rig.engine.run(asyncio.Event()), 3))
    assert rig.engine.fatal is not None and rig.kafka.committed() is None


def test_fr_bt_5_namespaced_topics() -> None:
    rig = make_rig(ns="a3")
    assert (rig.engine.source_topic, rig.engine.results_topic, rig.engine.dlq_topic) == (
        "a3.ai.tasks",
        "a3.ai.results",
        "a3.ai.tasks.dlq",
    )


def test_fr_bt_5_task_failed_examples_shape(domain_examples: dict[str, Any], validator: EventValidator) -> None:
    """Our failure event differs from the contract example only in producer, ids and values."""
    ex = copy.deepcopy(domain_examples["ai.task_failed"])
    ex["producer"] = "ai-service"
    ex["payload"]["error_code"] = "MODEL_UNAVAILABLE"
    assert validator.errors(ex) == []


# ── review follow-ups: supervision, budgets, shared outcome ──────────────────────────────────────────────────────
def test_fr_bt_5_supervisor_restarts_engine_after_publish_failure() -> None:
    pub = MemoryPublisher(fail_on=frozenset({RESULTS, DLQ}))
    rig = make_rig(pub=pub)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.supervise(stop, backoff_s=(0.01,)))
        await until(lambda: rig.engine.fatal is not None)
        assert rig.kafka.committed() is None
        pub.fail_on = frozenset()  # broker is back
        rig.kafka.feed(Msg(raw(precheck_task(1)), 0))  # the real broker re-delivers the uncommitted offset
        await until(lambda: len(rig.pub.on(RESULTS)) == 1 and rig.kafka.committed() == 1)
        assert rig.engine.running and rig.engine.fatal is None
        stop.set()
        await asyncio.wait_for(t, 3)

    run(go())
    assert rig.kafka.committed() == 1


def test_fr_bt_5_consumer_start_failure_closes_producer_and_is_retried() -> None:
    rig = make_rig()
    rig.kafka.fail_start = True

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.supervise(stop, backoff_s=(0.01,)))
        await until(lambda: rig.engine.fatal is not None and rig.pub.stopped)
        assert rig.engine.fatal == "engine run failed: ConnectionError" and not rig.engine.running
        rig.kafka.fail_start = False
        rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
        await until(lambda: rig.kafka.committed() == 1)
        stop.set()
        await asyncio.wait_for(t, 3)

    run(go())
    assert len(rig.results()) == 1


def test_fr_bt_5_handler_without_budget_is_rejected_at_startup() -> None:
    with pytest.raises(ValueError, match="budget"):
        make_rig(handlers={"ai.verify_requested": StubPrecheck()})


def test_fr_bt_5_waiting_duplicate_reuses_retryable_failure() -> None:
    """A duplicate that waited for a run ending in MODEL_UNAVAILABLE reuses that outcome: no second retry cycle, no
    second DLQ message and no second failure event."""
    gate = asyncio.Event()
    rig = make_rig(provider=FakeProvider(script=[Wait(gate, Fail()), Fail(), Fail(), Fail()]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(1)), 1))

    async def go() -> None:
        async def release() -> None:
            await until(lambda: len(rig.provider.calls) >= 1)
            await asyncio.sleep(0.01)
            gate.set()

        await asyncio.gather(run_until(rig, lambda: rig.kafka.committed() == 2), release())

    run(go())
    assert len(rig.provider.calls) == 4 and len(rig.dlq()) == 1
    [a] = rig.pub.on(RESULTS)
    assert json.loads(a.value or b"")["payload"]["error_code"] == "MODEL_UNAVAILABLE"
    assert rig.kafka.committed() == 2

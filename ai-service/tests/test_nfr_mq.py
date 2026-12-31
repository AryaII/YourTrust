"""NFR-MQ, the ai-service half: retry and DLQ of `ai.tasks` by events/README.md rule 3 (CI-A-017).

One block per sentence of the rule: the closed list of infrastructure errors (`yt_ai.retry.infrastructure_cause`),
permanent errors, outages longer than the 36 s of counted retries (fake clock), errors that count, the commit after
the ack, the WARN line per minute, and a duplicate delivery after a restart.
"""

from __future__ import annotations

import asyncio
import json
import logging
import socket
from typing import Any

import httpx
import pytest
from aiokafka import errors as kafka_errors

from yt_ai.content import ContentUnavailable, FakeContentSource
from yt_ai.content_http import CONNECT_TIMEOUT_S, TIMEOUT_S, HttpContentSource
from yt_ai.engine import Result, Task, TaskContext
from yt_ai.errors import invalid_output
from yt_ai.providers import FakeProvider, ProviderError, ProviderRefused
from yt_ai.providers.fake import Fail, Reply, Step, Wait
from yt_ai.publisher import MemoryPublisher, OutMessage, PublishError
from yt_ai.retry import Retry, infrastructure_cause
from yt_ai.tasks.precheck import handle_precheck

from .engine_kit import (
    DLQ,
    PASS,
    RESULTS,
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

OUTAGE = Fail("model down", cause=ConnectionRefusedError)  # on the list
REJECTED = Fail("model refused the key", status=401)  # not on the list: counts
LONG_OUTAGE = [1.0, 5.0, 30.0, 30.0, 30.0, 30.0]  # 126 s on the fake clock, well past the 36 s of counted retries


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def failed(rig: Rig) -> list[dict[str, Any]]:
    return [e for e in rig.results() if e["event_type"] == "ai.task_failed"]


def chained(outer: BaseException, inner: BaseException) -> BaseException:
    """`raise outer from inner`, as our adapters do."""
    try:
        raise outer from inner
    except BaseException as e:
        return e


def in_except(outer: BaseException, inner: BaseException) -> BaseException:
    """`outer` raised while handling `inner` (implicit __context__, as `raise ... from None` keeps it too)."""
    try:
        try:
            raise inner
        except BaseException:
            raise outer from None
    except BaseException as e:
        return e


# ── the closed list: one function ────────────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize(
    ("exc", "cause"),
    [
        (ConnectionRefusedError(), "connection_refused"),
        (ConnectionResetError(), "connection_reset"),
        (BrokenPipeError(), "connection_reset"),
        (socket.gaierror(), "dns"),
        # model provider
        (ProviderError("x", status=502), "http_502"),
        (ProviderError("x", status=503), "http_503"),
        (ProviderError("x", status=504), "http_504"),
        # from the model provider only: throttling, quota and 500 are per account (CI-D-020 (1))
        (ProviderError("quota", status=429), "http_429"),
        (ProviderError("vendor bug", status=500), "http_500"),
        (chained(ProviderError("x"), httpx.ConnectTimeout("t")), "connect_timeout"),
        (chained(ProviderError("x"), chained(httpx.ConnectError("c"), socket.gaierror())), "dns"),
        (chained(ProviderError("x"), httpx.ConnectError("c")), "connection_refused"),
        (chained(ProviderError("x"), httpx.RemoteProtocolError("server disconnected")), "connection_reset"),
        # content API (content_http raises `from None`: the transport error stays in __context__)
        (ContentUnavailable("x", status=503), "http_503"),
        (in_except(ContentUnavailable("x"), httpx.ConnectTimeout("t")), "connect_timeout"),
        (in_except(ContentUnavailable("x"), httpx.ReadError("r")), "connection_reset"),
        # Kafka
        (chained(PublishError("x"), kafka_errors.KafkaConnectionError()), "connection_refused"),
        (chained(PublishError("x"), kafka_errors.KafkaTimeoutError()), "timeout"),
        (chained(PublishError("x"), kafka_errors.RequestTimedOutError()), "timeout"),
        (chained(PublishError("x"), kafka_errors.NotLeaderForPartitionError()), "shutting_down"),
        (chained(PublishError("x"), kafka_errors.NoBrokersAvailable()), "connection_refused"),
    ],
)
def test_nfr_mq_infrastructure_errors_are_on_the_closed_list(exc: BaseException, cause: str) -> None:
    assert infrastructure_cause(exc) == cause


@pytest.mark.parametrize(
    "exc",
    [
        ProviderError("not configured"),
        ProviderError("bad request", status=400),
        ProviderError("bad key", status=401),
        ProviderError("access denied", status=403),
        ProviderError("no such model", status=404),
        ProviderRefused("refused", status=400),
        ContentUnavailable("not configured"),
        ContentUnavailable("x", status=500),
        ContentUnavailable("x", status=429),  # 429 and 500 are outages from the model provider only (CI-D-020 (1))
        ContentUnavailable("x", status=401),
        in_except(ContentUnavailable("not json"), json.JSONDecodeError("m", "d", 0)),
        chained(PublishError("x"), kafka_errors.MessageSizeTooLargeError()),
        PublishError("x"),
        ValueError("bug"),
        KeyError("bug"),
        ConnectionError("generic"),  # neither a refusal nor a reset
        in_except(ValueError("bug while handling a timeout"), TimeoutError()),  # a bug is judged by its own type
        invalid_output(),  # a model answer that fails validation is not infrastructure
        # A deadline after the request was sent counts (CI-D-006 (3)): our own per-call limit ...
        TimeoutError(),
        chained(ProviderError("x"), TimeoutError()),
        in_except(ContentUnavailable("timeout"), TimeoutError()),  # content_http's 5 s total
        # ... and httpx's timeouts other than the connect phase, told apart by type
        chained(ProviderError("x"), httpx.ReadTimeout("t")),
        chained(ProviderError("x"), httpx.WriteTimeout("t")),
        chained(ProviderError("x"), httpx.PoolTimeout("t")),
        in_except(ContentUnavailable("x"), httpx.ReadTimeout("t")),
        chained(ProviderError("connect timeout"), httpx.ReadTimeout("connect timeout")),  # the message is not read
    ],
)
def test_nfr_mq_everything_else_counts(exc: BaseException) -> None:
    assert infrastructure_cause(exc) is None


# ── timeouts: connecting (outage) against a deadline after the request was sent (counts), CI-D-006 (3) ─────────────
class _ConnectTimeout(httpx.ConnectTimeout):
    def __init__(self) -> None:
        super().__init__("connect timed out")


class _ReadTimeout(httpx.ReadTimeout):
    def __init__(self) -> None:
        super().__init__("read timed out")


def test_nfr_mq_model_connect_timeout_is_an_outage_waited_out() -> None:
    """The provider could not open a connection: not counted, waited out past the 36 s of counted retries."""
    script: list[Step] = [Fail("connect", cause=_ConnectTimeout)] * 6
    script.append(Reply(PASS))
    rig = make_rig(provider=FakeProvider(script=script), sleep_advances_clock=True)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == LONG_OUTAGE
    assert [e["event_type"] for e in rig.results()] == ["ai.precheck_completed"] and rig.dlq() == []


def test_nfr_mq_model_read_timeout_counts_then_dead_letter() -> None:
    """The request reached the provider and the answer did not come in time: counts, 3 retries, MODEL_UNAVAILABLE."""
    rig = make_rig(provider=FakeProvider(script=[Fail("read", cause=_ReadTimeout)] * 4 + [Reply(PASS)]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and len(rig.provider.calls) == 4
    [ev] = failed(rig)
    assert ev["payload"]["error_code"] == "MODEL_UNAVAILABLE"
    [dead] = rig.dlq()
    assert dict(dead.headers)["x-error"] == b"model_unavailable" and dict(dead.headers)["x-attempts"] == b"4"


def test_nfr_mq_model_call_always_past_the_limit_dead_letters_and_next_task_runs(
    caplog: pytest.LogCaptureFixture,
) -> None:
    """A task whose model call never ends: our own limit (`YT_AI_CALL_TIMEOUT_S` + grace) passes on each of the 4
    calls, the task ends with MODEL_UNAVAILABLE and a dead letter, and the partition moves on to the next task."""
    never = asyncio.Event()
    rig = make_rig(
        provider=FakeProvider(canned={"precheck": PASS}, script=[Wait(never)] * 4),
        call_grace_s=0.0,
        call_timeout_s=0.01,
        workers=1,
    )
    first, second = Msg(raw(precheck_task(1)), 0), Msg(raw(precheck_task(2)), 1)
    rig.kafka.feed(first, second)
    with caplog.at_level(logging.WARNING, logger="yt_ai"):
        run(run_until(rig, lambda: rig.kafka.committed() == 2))
    assert rig.sleep.delays == [1.0, 5.0, 30.0]  # counted, not the endless outage backoff
    assert len(rig.provider.calls) == 5  # 4 for the hanging task, 1 for the next one
    assert [(e["event_type"], e["payload"]["task_id"]) for e in rig.results()] == [
        ("ai.task_failed", ulid(1)),
        ("ai.precheck_completed", ulid(2)),
    ]
    assert failed(rig)[0]["payload"]["error_code"] == "MODEL_UNAVAILABLE"
    [dead] = rig.dlq()
    assert (dead.key, dead.value) == (first.key, first.value)
    assert dict(dead.headers)["x-error"] == b"model_unavailable" and dict(dead.headers)["x-attempts"] == b"4"
    assert rig.engine.fatal is None
    assert not any(r.getMessage() == "waiting on infrastructure" for r in caplog.records)
    assert sum(r.getMessage() == "model call failed" for r in caplog.records) == 4  # WARN on every counted try


def _mock_client(exc: BaseException | None, seen: list[httpx.Request]) -> httpx.AsyncClient:
    def handler(req: httpx.Request) -> httpx.Response:
        seen.append(req)
        if exc is not None:
            raise exc
        return httpx.Response(500)

    return httpx.AsyncClient(transport=httpx.MockTransport(handler), trust_env=False)


@pytest.mark.parametrize(
    ("exc", "cause"),
    [
        (httpx.ConnectTimeout("t"), "connect_timeout"),
        (httpx.ReadTimeout("t"), None),
        (httpx.WriteTimeout("t"), None),
        (httpx.PoolTimeout("t"), None),
    ],
)
def test_nfr_mq_content_api_timeouts_told_apart_by_type(exc: BaseException, cause: str | None) -> None:
    async def go() -> BaseException:
        seen: list[httpx.Request] = []
        async with _mock_client(exc, seen) as client:
            src = HttpContentSource("http://server:8080", "stub-token-0001", client)  # gitleaks:allow
            with pytest.raises(ContentUnavailable) as info:
                await src.evidence(ulid(4001), "a" * 64)
        return info.value

    assert infrastructure_cause(run(go())) == cause


def test_nfr_mq_content_api_connect_limit_is_inside_the_total() -> None:
    """The connect phase has its own limit, well inside the 5 s total, so an unreachable server raises
    httpx.ConnectTimeout (outage) before our total deadline (counts) can fire."""

    async def go(timeout_s: float) -> dict[str, float]:
        seen: list[httpx.Request] = []
        async with _mock_client(None, seen) as client:
            src = HttpContentSource(
                "http://server:8080", "stub-token-0001", client, timeout_s=timeout_s
            )  # gitleaks:allow
            with pytest.raises(ContentUnavailable):
                await src.evidence(ulid(4001), "a" * 64)
        timeout: dict[str, float] = seen[0].extensions["timeout"]
        return timeout

    t = run(go(TIMEOUT_S))
    assert t["connect"] == CONNECT_TIMEOUT_S and CONNECT_TIMEOUT_S <= TIMEOUT_S * 0.5
    assert t["read"] == t["write"] == t["pool"] == TIMEOUT_S
    assert run(go(0.2))["connect"] == 0.1  # a short total keeps the connect phase at half of it


def test_nfr_mq_retry_backoff_and_counting() -> None:
    slept: list[float] = []

    async def sleep(s: float) -> None:
        slept.append(s)

    async def go() -> list[bool]:
        r = Retry([1.0, 5.0, 30.0], sleep)
        outage = ConnectionResetError()
        out = [await r.wait(outage, "model") for _ in range(5)]  # 1, 5, 30, 30, 30: never gives up
        assert r.counted == 0 and r.attempts == 1
        out += [await r.wait(ValueError(), "model") for _ in range(4)]  # 1, 5, 30, then used up
        assert r.attempts == 4
        out.append(await r.wait(outage, "model"))  # an outage after that still waits (backoff from the start)
        return out

    assert run(go()) == [True] * 5 + [True, True, True, False] + [True]
    assert slept == [1.0, 5.0, 30.0, 30.0, 30.0, 1.0, 5.0, 30.0, 1.0]


# ── permanent: to the DLQ at once ────────────────────────────────────────────────────────────────────────────────
def test_nfr_mq_permanent_error_dead_lettered_at_once() -> None:
    rig = make_rig()
    rig.kafka.feed(Msg(b"not json", 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    [dead] = rig.dlq()
    assert dict(dead.headers)["x-error"] == b"not_json" and dict(dead.headers)["x-attempts"] == b"1"
    assert rig.sleep.delays == [] and rig.pub.on(RESULTS) == []


# ── infrastructure: not counted, without limit, the partition waits, catches up after the outage ─────────────────
def test_nfr_mq_model_outage_longer_than_36s_waits_then_one_result(caplog: pytest.LogCaptureFixture) -> None:
    rig = make_rig(provider=FakeProvider(script=[OUTAGE] * 6 + [Reply(PASS)]), sleep_advances_clock=True)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    with caplog.at_level(logging.WARNING, logger="yt_ai"):
        run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == LONG_OUTAGE
    assert [e["event_type"] for e in rig.results()] == ["ai.precheck_completed"]
    assert rig.dlq() == [] and failed(rig) == [] and rig.engine.fatal is None
    # one WARN per minute: at t=0 and t=66 s (failures at 0, 1, 6, 36, 66, 96 s), with where and what it waits on
    waits = [r for r in caplog.records if r.getMessage() == "waiting on infrastructure"]
    assert len(waits) == 2
    w = waits[0].__dict__
    assert (w["group"], w["topic"], w["partition"], w["dependency"], w["cause"]) == (
        "ai-service",
        "ai.tasks",
        0,
        "model",
        "connection_refused",
    )
    assert not any(r.getMessage() == "model call failed" for r in caplog.records)  # per-try lines are DEBUG


@pytest.mark.parametrize("status", [429, 500, 502, 503, 504])
def test_nfr_mq_model_gateway_errors_are_waited_out(status: int) -> None:
    rig = make_rig(provider=FakeProvider(script=[Fail(status=status)] * 6 + [Reply(PASS)]))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == LONG_OUTAGE and failed(rig) == [] and rig.dlq() == []


def test_nfr_mq_content_outage_longer_than_36s_waits_then_one_result() -> None:
    src = FakeContentSource(prechecks={ulid(1): simple_input("requirements", "body")}, down=6)
    rig = make_rig(handlers={"ai.precheck_requested": StubPrecheck(read_content=True)}, content=src)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == LONG_OUTAGE
    assert [e["event_type"] for e in rig.results()] == ["ai.precheck_completed"] and rig.dlq() == []
    assert len(rig.provider.calls) == 1


class FlakyBroker(MemoryPublisher):
    """The broker is down (an outage, not counted) for the first `down_for` sends, then acknowledges."""

    def __init__(self, down_for: int) -> None:
        super().__init__()
        self.down_for = down_for

    async def send(self, msg: OutMessage) -> None:
        if self.down_for > 0:
            self.down_for -= 1
            self.attempts += 1
            raise PublishError("KafkaConnectionError") from kafka_errors.KafkaConnectionError()
        await super().send(msg)


def test_nfr_mq_kafka_outage_longer_than_36s_waits_in_place_then_publishes_once() -> None:
    rig = make_rig(pub=FlakyBroker(down_for=6))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == LONG_OUTAGE and rig.engine.fatal is None
    assert len(rig.pub.on(RESULTS)) == 1 and rig.dlq() == [] and len(rig.provider.calls) == 1


def test_nfr_mq_partition_waits_during_an_outage_and_catches_up() -> None:
    """While message 0 waits on the model, message 1 completes, but nothing is committed past offset 0. When the
    outage ends, both are committed and nothing is dead-lettered."""
    gate = asyncio.Event()
    provider = FakeProvider(script=[OUTAGE, OUTAGE, Wait(gate, OUTAGE), Reply(PASS), OUTAGE, Reply(PASS)])
    rig = make_rig(provider=provider)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.run(stop))
        await until(lambda: len(provider.calls) == 3)  # message 0 is in its outage
        rig.kafka.feed(Msg(raw(precheck_task(2)), 1))
        await until(lambda: len(rig.pub.on(RESULTS)) == 1)  # message 1 is done
        await asyncio.sleep(0.01)
        assert rig.kafka.committed() is None and rig.dlq() == [] and rig.engine.running
        gate.set()
        await until(lambda: rig.kafka.committed() == 2)
        stop.set()
        await asyncio.wait_for(t, 3)

    run(go())
    assert len(rig.pub.on(RESULTS)) == 2 and rig.dlq() == [] and failed(rig) == []


# ── any other error: 3 counted retries (1 s, 5 s, 30 s), then the DLQ with x-error and x-attempts ─────────────────
def test_nfr_mq_model_error_that_counts_dead_letters_after_three_retries() -> None:
    rig = make_rig(provider=FakeProvider(script=[REJECTED] * 4 + [Reply(PASS)]))
    msg = Msg(raw(precheck_task(1)), 0)
    rig.kafka.feed(msg)
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and len(rig.provider.calls) == 4
    [ev] = failed(rig)
    assert ev["payload"]["error_code"] == "MODEL_UNAVAILABLE" and ev["payload"]["retryable"] is True
    [dead] = rig.dlq()
    assert (dead.key, dead.value) == (msg.key, msg.value)
    assert dict(dead.headers)["x-error"] == b"model_unavailable" and dict(dead.headers)["x-attempts"] == b"4"


def test_nfr_mq_outage_waits_do_not_use_up_the_counted_retries() -> None:
    script: list[Step] = [REJECTED, OUTAGE, OUTAGE, REJECTED, OUTAGE, OUTAGE, OUTAGE, REJECTED, Reply(PASS)]
    rig = make_rig(provider=FakeProvider(script=script))
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert [e["event_type"] for e in rig.results()] == ["ai.precheck_completed"] and rig.dlq() == []
    # counted: 1, 5, 30; each outage starts its backoff again at 1 s
    assert rig.sleep.delays == [1.0, 1.0, 5.0, 5.0, 1.0, 5.0, 30.0, 30.0]


def test_nfr_mq_counted_retries_are_per_message_across_steps() -> None:
    """Two content errors and two model errors that count use up the 3 retries of one message."""
    src = FakeContentSource(prechecks={ulid(1): simple_input("requirements", "body")}, outages=2)
    rig = make_rig(
        handlers={"ai.precheck_requested": StubPrecheck(read_content=True)},
        content=src,
        provider=FakeProvider(script=[REJECTED, REJECTED, Reply(PASS)]),
    )
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and len(rig.provider.calls) == 2
    assert dict(rig.dlq()[0].headers)["x-attempts"] == b"4"


def test_nfr_mq_handler_bug_counts_then_internal_and_dlq() -> None:
    runs: list[int] = []

    async def buggy(task: Task, ctx: TaskContext) -> Result:
        runs.append(1)
        raise KeyError("bug")

    rig = make_rig(handlers={"ai.precheck_requested": buggy})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert len(runs) == 4 and rig.sleep.delays == [1.0, 5.0, 30.0]
    assert failed(rig)[0]["payload"]["error_code"] == "INTERNAL"
    h = dict(rig.dlq()[0].headers)
    assert (h["x-error"], h["x-attempts"]) == (b"handler_error", b"4")


def test_nfr_mq_timeout_escaping_a_handler_counts() -> None:
    """Outages are waited out inside `ctx`; an exception that escapes the handler is a bug even if it looks like a
    timeout, so it counts and cannot hold the partition (review finding)."""

    async def buggy(task: Task, ctx: TaskContext) -> Result:
        raise TimeoutError

    rig = make_rig(handlers={"ai.precheck_requested": buggy})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == [1.0, 5.0, 30.0] and dict(rig.dlq()[0].headers)["x-error"] == b"handler_error"


def test_nfr_mq_commit_failures_warn_once_per_minute(caplog: pytest.LogCaptureFixture) -> None:
    rig = make_rig()
    rig.kafka.fail_commit = True
    rig.kafka.feed(*[Msg(raw(precheck_task(n)), n) for n in range(1, 6)])
    with caplog.at_level(logging.WARNING, logger="yt_ai"):
        run(run_until(rig, lambda: len(rig.pub.on(RESULTS)) == 5))
    assert sum(r.getMessage() == "offset commit failed" for r in caplog.records) == 1  # the fake clock stands still


def test_nfr_mq_handler_error_once_then_result() -> None:
    stub = StubPrecheck()
    runs: list[int] = []

    async def flaky(task: Task, ctx: TaskContext) -> Result:
        runs.append(1)
        if len(runs) == 1:
            raise RuntimeError("first run fails")
        return await stub(task, ctx)

    rig = make_rig(handlers={"ai.precheck_requested": flaky})
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert rig.sleep.delays == [1.0] and [e["event_type"] for e in rig.results()] == ["ai.precheck_completed"]


def test_nfr_mq_invalid_model_answer_is_not_an_outage() -> None:
    """A model answer that fails validation takes one repair call and ends as INVALID_OUTPUT: no waiting, no DLQ."""
    src = FakeContentSource(prechecks={ulid(1): simple_input("requirements of the bounty", "body")})
    provider = FakeProvider(script=[Reply({}), Reply({"result": "maybe"})])
    rig = make_rig(handlers={"ai.precheck_requested": handle_precheck}, content=src, provider=provider)
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert len(provider.calls) == 2 and rig.sleep.delays == [] and rig.dlq() == []
    assert failed(rig)[0]["payload"]["error_code"] == "INVALID_OUTPUT"


# ── the offset is committed only after the result or the dead letter is acknowledged ─────────────────────────────
class GatedBroker(MemoryPublisher):
    """Down (an outage) for one topic until `up` is set."""

    def __init__(self, topic: str) -> None:
        super().__init__()
        self.topic = topic
        self.up = asyncio.Event()

    async def send(self, msg: OutMessage) -> None:
        if msg.topic == self.topic and not self.up.is_set():
            self.attempts += 1
            raise PublishError("KafkaTimeoutError") from kafka_errors.KafkaTimeoutError()
        await super().send(msg)


@pytest.mark.parametrize(("topic", "value"), [(RESULTS, raw(precheck_task(1))), (DLQ, b"not json")])
def test_nfr_mq_no_commit_until_the_broker_acknowledges(topic: str, value: bytes) -> None:
    pub = GatedBroker(topic)
    rig = make_rig(pub=pub)
    rig.kafka.feed(Msg(value, 0))

    async def go() -> None:
        stop = asyncio.Event()
        t = asyncio.create_task(rig.engine.run(stop))
        await until(lambda: pub.attempts >= 5)
        assert rig.kafka.committed() is None and pub.sent == []
        pub.up.set()
        await until(lambda: rig.kafka.committed() == 1)
        stop.set()
        await asyncio.wait_for(t, 3)

    run(go())
    assert len(pub.on(topic)) == 1


# ── duplicate delivery after a restart: one model call, one result ──────────────────────────────────────────────
def test_nfr_mq_duplicate_after_engine_restart_one_model_call_one_result() -> None:
    """The result is acknowledged but the commit fails, then the engine restarts its consumer (as `supervise` does
    after a fatal stop): the broker delivers the message again. No second model call, no second result."""
    rig = make_rig()
    rig.kafka.fail_commit = True
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))
    run(run_until(rig, lambda: len(rig.pub.on(RESULTS)) == 1))
    assert rig.kafka.committed() is None

    rig.kafka.fail_commit = False
    rig.kafka.feed(Msg(raw(precheck_task(1)), 0))  # redelivered from the last committed position
    run(run_until(rig, lambda: rig.kafka.committed() == 1))
    assert len(rig.provider.calls) == 1 and len(rig.pub.on(RESULTS)) == 1
    assert rig.engine.counts["duplicate"] == 1

"""Test doubles for the task engine: a scripted Kafka consumer, a fake clock and sleep, and a stub pre-check handler.

The stub handler only exercises the engine (PR 1). The real pre-check handler, prompts and schema arrive in PR 2.
"""

from __future__ import annotations

import asyncio
import json
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Any

from yt_ai.config import Settings
from yt_ai.consumer import OnRevoked
from yt_ai.content import ContentSource, FakeContentSource, PrecheckInput, PrecheckItem
from yt_ai.engine import Handler, Result, Task, TaskContext, TaskEngine
from yt_ai.events import EventValidator
from yt_ai.providers import CompletionRequest, FakeProvider
from yt_ai.publisher import MemoryPublisher, OutMessage

from .conftest import SCHEMAS

TASKS = "ai.tasks"
RESULTS = "ai.results"
DLQ = "ai.tasks.dlq"
STUB_INSTRUCTIONS = "engine test stub"
PASS = {"result": "pass", "reasons": []}


@dataclass(frozen=True)
class TP:
    topic: str
    partition: int


@dataclass
class Msg:
    value: bytes | None
    offset: int
    partition: int = 0
    topic: str = TASKS
    key: bytes | None = b"01HZZZZZZZZZZZZZZZZZZ00001"
    headers: Sequence[tuple[str, bytes]] = (("x-request-id", b"req-0001"),)


class FakeKafka:
    """Stands in for AIOKafkaConsumer. `feed` queues messages; getmany honours max_records and records it."""

    def __init__(self) -> None:
        self.queue: list[Msg] = []
        self.commits: list[dict[Any, int]] = []
        self.max_records_seen: list[int | None] = []
        self.started = self.stopped = False
        self.on_revoked: OnRevoked | None = None
        self.fail_commit = False
        self.fail_start = False

    def feed(self, *msgs: Msg) -> None:
        self.queue.extend(msgs)

    async def start(self) -> None:
        if self.fail_start:
            raise ConnectionError("fake broker unreachable")
        self.started = True

    async def stop(self) -> None:
        self.stopped = True

    async def getmany(
        self, *partitions: Any, timeout_ms: int = 0, max_records: int | None = None
    ) -> dict[Any, list[Any]]:
        self.max_records_seen.append(max_records)
        n = len(self.queue) if max_records is None else max_records
        batch, self.queue = self.queue[:n], self.queue[n:]
        if not batch:
            await asyncio.sleep(timeout_ms / 1000)
            return {}
        out: dict[Any, list[Any]] = {}
        for m in batch:
            out.setdefault(TP(m.topic, m.partition), []).append(m)
        return out

    async def commit(self, offsets: dict[Any, int]) -> None:
        if self.fail_commit:
            raise RuntimeError("CommitFailedError")
        self.commits.append(dict(offsets))

    def committed(self, partition: int = 0) -> int | None:
        """The last committed offset of a partition (None = never committed)."""
        tp = TP(TASKS, partition)
        last = None
        for c in self.commits:
            if tp in c:
                last = c[tp]
        return last


class FakeClock:
    def __init__(self, start: datetime | None = None, step: timedelta = timedelta(milliseconds=0)) -> None:
        self.now = start or datetime(2026, 12, 21, 8, 30, tzinfo=UTC)
        self.step = step

    def __call__(self) -> datetime:
        t = self.now
        self.now = self.now + self.step
        return t


class FakeSleep:
    """Records the delays and returns at once. With `clock`, each sleep also moves that fake clock forward, so an
    outage of minutes passes on the clock without real waiting (NFR-MQ tests)."""

    def __init__(self, clock: FakeClock | None = None) -> None:
        self.delays: list[float] = []
        self._clock = clock

    async def __call__(self, s: float) -> None:
        self.delays.append(s)
        if self._clock is not None:
            self._clock.now += timedelta(seconds=s)
        await asyncio.sleep(0)


@dataclass
class StubPrecheck:
    """Minimal pre-check handler: one model call, echo the ids and round, copy result/reasons from the output.
    `gates` blocks the task whose submission id is a key until the event is set (ordering tests)."""

    gates: Mapping[str, asyncio.Event] = field(default_factory=dict)
    read_content: bool = False
    seen: list[str] = field(default_factory=list)
    active: int = 0
    max_active: int = 0

    async def __call__(self, task: Task, ctx: TaskContext) -> Result:
        self.active += 1
        self.max_active = max(self.max_active, self.active)
        try:
            p = task.payload
            self.seen.append(p["submission_id"])
            gate = self.gates.get(p["submission_id"])
            if gate is not None:
                await gate.wait()
            data: dict[str, Any] = {"round": p["round"]}
            if self.read_content:
                src = ctx.content
                inp = await ctx.read(lambda: src.precheck_input(p["bounty_id"], p["submission_id"]))
                data["submission"] = inp.items[0].body
            res = await ctx.complete(
                CompletionRequest(
                    task="precheck",
                    instructions=STUB_INSTRUCTIONS,
                    data=data,
                    max_output_tokens=ctx.settings.precheck_max_output_tokens,
                )
            )
            payload = {
                "task_id": task.task_id,
                "bounty_id": p["bounty_id"],
                "submission_id": p["submission_id"],
                "round": p["round"],
                "result": res.output.get("result"),
                "reasons": res.output.get("reasons"),
                "model": ctx.model,
                "tokens_in": ctx.tokens_in,
                "tokens_out": ctx.tokens_out,
                "latency_ms": ctx.latency_ms,
            }
            for k, v in res.output.items():  # lets a test inject an extra key -> our own event becomes invalid
                if k not in ("result", "reasons"):
                    payload[k] = v
            return Result("ai.precheck_completed", "bounty", p["bounty_id"], payload)
        finally:
            self.active -= 1


def ulid(n: int) -> str:
    return f"01HZZZZZZZZZZZZZZZZZZ{n:05d}"


def simple_input(
    requirements: str,
    body: str,
    *,
    note: str | None = None,
    source_url: str | None = None,
    material_count: int = 0,
    stance: str = "support",
) -> PrecheckInput:
    """A pre-check input with one evidence item. The fake source does not check the ids, the handler never reads
    them (it echoes the task's), so they are fixed placeholders."""
    item = PrecheckItem(stance, body, source_url, material_count)
    return PrecheckInput(ulid(0), ulid(0), 1, requirements, (item,), note)


def precheck_task(n: int = 1, round_: int = 1, request_id: str | None = "req-0001") -> dict[str, Any]:
    return {
        "event_id": f"11111111-1111-4111-8111-{n:012d}",
        "event_type": "ai.precheck_requested",
        "event_version": 1,
        "occurred_at": "2026-12-21T08:30:00Z",
        "aggregate_type": "bounty",
        "aggregate_id": ulid(n),
        "request_id": request_id,
        "producer": "server",
        "payload": {"task_id": ulid(n), "bounty_id": ulid(n), "submission_id": ulid(n), "round": round_},
    }


def distinct_precheck_task(n: int = 1, round_: int = 1) -> dict[str, Any]:
    """Like precheck_task, but task, bounty and submission ids differ, so a swapped id is caught (review finding)."""
    ev = precheck_task(n, round_)
    ev["aggregate_id"] = ulid(1000 + n)
    ev["payload"].update(task_id=ulid(n), bounty_id=ulid(1000 + n), submission_id=ulid(2000 + n))
    return ev


def raw(event: Mapping[str, Any]) -> bytes:
    return json.dumps(event).encode()


@dataclass
class Rig:
    engine: TaskEngine
    kafka: FakeKafka
    pub: MemoryPublisher
    provider: FakeProvider
    sleep: FakeSleep
    clock: FakeClock
    content: ContentSource

    def results(self) -> list[dict[str, Any]]:
        return [json.loads(m.value or b"") for m in self.pub.on(RESULTS)]

    def dlq(self) -> list[OutMessage]:
        return self.pub.on(DLQ)


def make_rig(
    handlers: Mapping[str, Handler] | None = None,
    provider: FakeProvider | None = None,
    content: ContentSource | None = None,
    pub: MemoryPublisher | None = None,
    clock: FakeClock | None = None,
    drain_timeout_s: float = 2.0,
    call_grace_s: float = 2.0,
    sleep_advances_clock: bool = False,
    **settings: Any,
) -> Rig:
    s = Settings(schema_dir=SCHEMAS, **settings)
    kafka = FakeKafka()
    provider = provider or FakeProvider(canned={"precheck": PASS})
    content = content or FakeContentSource()
    pub = pub or MemoryPublisher()
    clock = clock or FakeClock()
    sleep = FakeSleep(clock if sleep_advances_clock else None)

    def factory(_s: Settings, on_revoked: OnRevoked) -> FakeKafka:
        kafka.on_revoked = on_revoked
        return kafka

    engine = TaskEngine(
        s,
        EventValidator(SCHEMAS),
        provider=provider,
        content=content,
        publisher=pub,
        handlers=handlers if handlers is not None else {"ai.precheck_requested": StubPrecheck()},
        consumer_factory=factory,
        clock=clock,
        sleep=sleep,
        call_grace_s=call_grace_s,
        drain_timeout_s=drain_timeout_s,
        poll_timeout_ms=1,
    )
    return Rig(engine, kafka, pub, provider, sleep, clock, content)


async def until(cond: Callable[[], bool], limit_s: float = 3.0) -> None:
    """Poll the engine's observable state (lists and counters, no events to await) until `cond()` holds."""
    loop = asyncio.get_running_loop()
    deadline = loop.time() + limit_s
    while not cond() and loop.time() < deadline:  # noqa: ASYNC110 - polling plain state, there is no event
        await asyncio.sleep(0.001)


async def run_until(rig: Rig, cond: Callable[[], bool], limit_s: float = 3.0) -> None:
    """Run the engine until `cond()` holds and the queue is empty and nothing is in flight, then stop it."""
    stop = asyncio.Event()
    task = asyncio.create_task(rig.engine.run(stop))
    await until(lambda: task.done() or (cond() and not rig.kafka.queue and not rig.engine._inflight), limit_s)
    await asyncio.sleep(0.01)  # one more loop turn: the watermark commit after the last task
    stop.set()
    await asyncio.wait_for(task, limit_s)

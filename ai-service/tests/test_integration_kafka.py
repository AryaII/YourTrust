"""FR-BT-5, through the real broker: ai.precheck_requested on `<ns>.ai.tasks` -> ai.precheck_completed on
`<ns>.ai.results`. Marked `integration` (run by `make test-int`); skipped when no broker answers within 2 s.

Reads YT_TEST_KAFKA_BROKERS (falls back to YT_KAFKA_BROKERS) and YT_NS. The handler is the real pre-check handler with
the fake provider and a fake content source: this proves commit, publish and envelope on a real broker, not model
quality.
It never touches real work in the namespace: it reads with its own throwaway consumer group and hands the engine only
the message it produced itself (matched by key), so other tasks are neither answered nor committed under the
production group `<ns>.ai-service`.
"""

from __future__ import annotations

import asyncio
import json
import os
import secrets
import socket
from typing import Any

import pytest

from yt_ai.config import Settings
from yt_ai.consumer import Consumer, OnRevoked
from yt_ai.content import FakeContentSource, PrecheckInput
from yt_ai.engine import TaskEngine, event_id
from yt_ai.events import EventValidator
from yt_ai.ns import NS
from yt_ai.providers import FakeProvider
from yt_ai.publisher import KafkaPublisher
from yt_ai.tasks.precheck import handle_precheck

from .conftest import SCHEMAS
from .engine_kit import PASS, precheck_task

pytestmark = pytest.mark.integration

CROCKFORD = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"


def _brokers() -> list[str]:
    raw = os.environ.get("YT_TEST_KAFKA_BROKERS") or os.environ.get("YT_KAFKA_BROKERS") or ""
    return [b.strip() for b in raw.split(",") if b.strip()]


def _reachable(brokers: list[str]) -> bool:
    for b in brokers:
        host, _, port = b.rpartition(":")
        try:
            socket.create_connection((host, int(port)), timeout=2).close()
            return True
        except (OSError, ValueError):
            continue
    return False


class _OnlyKey:
    """Wraps a consumer and drops every message whose key is not ours (the group is throwaway, so dropping is safe)."""

    def __init__(self, inner: Any, key: bytes) -> None:
        self._inner, self._key = inner, key

    async def start(self) -> None:
        await self._inner.start()

    async def stop(self) -> None:
        await self._inner.stop()

    async def getmany(
        self, *partitions: Any, timeout_ms: int = 0, max_records: int | None = None
    ) -> dict[Any, list[Any]]:
        batches = await self._inner.getmany(*partitions, timeout_ms=timeout_ms, max_records=max_records)
        out = {tp: [m for m in msgs if m.key == self._key] for tp, msgs in batches.items()}
        return {tp: msgs for tp, msgs in out.items() if msgs}

    async def commit(self, offsets: dict[Any, int]) -> None:
        await self._inner.commit(offsets)


def _ulid() -> str:
    return "01J" + "".join(secrets.choice(CROCKFORD) for _ in range(23))


def test_fr_bt_5_integration_precheck_round_trip_through_kafka(validator: EventValidator) -> None:
    brokers = _brokers()
    if not brokers or not _reachable(brokers):
        pytest.skip("no Kafka broker reachable (YT_TEST_KAFKA_BROKERS); the owner runs this on the host")
    asyncio.run(_round_trip(brokers, os.environ.get("YT_NS", ""), validator))


async def _round_trip(brokers: list[str], ns_name: str, validator: EventValidator) -> None:
    from aiokafka import AIOKafkaConsumer, AIOKafkaProducer, TopicPartition

    ns = NS(ns_name)
    s = Settings(ns=ns_name, kafka_brokers=brokers, schema_dir=SCHEMAS)
    task = precheck_task(1)
    tid = _ulid()
    bid, sid = _ulid(), _ulid()  # three distinct ids, so a swapped id is caught
    task["aggregate_id"] = bid
    task["payload"].update(task_id=tid, bounty_id=bid, submission_id=sid)

    reader = AIOKafkaConsumer(bootstrap_servers=",".join(brokers), enable_auto_commit=False)
    await reader.start()
    try:
        results = ns.topic("ai.results")
        parts = reader.partitions_for_topic(results) or set()
        if not parts:
            await reader.stop()
            pytest.skip(f"topic {results} missing in this namespace (owner: make ns-create)")
        tps = [TopicPartition(results, p) for p in parts]
        reader.assign(tps)
        await reader.seek_to_end(*tps)

        producer = AIOKafkaProducer(bootstrap_servers=",".join(brokers))
        await producer.start()
        try:
            await producer.send_and_wait(ns.topic("ai.tasks"), json.dumps(task).encode(), key=bid.encode())
        finally:
            await producer.stop()

        def factory(_s: Settings, _on_revoked: OnRevoked) -> Consumer:
            inner = AIOKafkaConsumer(
                ns.topic("ai.tasks"),
                bootstrap_servers=",".join(brokers),
                group_id=ns.group(f"ai-service-it-{tid.lower()}"),  # throwaway group, never the production one
                enable_auto_commit=False,
                auto_offset_reset="earliest",  # no race with the produce above; foreign messages are filtered out
            )
            return _OnlyKey(inner, bid.encode())

        engine = TaskEngine(
            s,
            validator,
            provider=FakeProvider(canned={"precheck": PASS}),
            content=FakeContentSource(prechecks={sid: PrecheckInput("提供 2 个可靠来源。", "来源一、来源二。")}),
            publisher=KafkaPublisher(s),
            handlers={"ai.precheck_requested": handle_precheck},
            consumer_factory=factory,
        )
        stop = asyncio.Event()
        run = asyncio.create_task(engine.run(stop))
        found: dict[str, Any] | None = None
        try:
            async with asyncio.timeout(60):
                while found is None:
                    batch = await reader.getmany(timeout_ms=500)
                    for msgs in batch.values():
                        for m in msgs:
                            ev = json.loads(m.value)
                            if ev.get("payload", {}).get("task_id") == tid:
                                found = ev
                                assert m.key == bid.encode()  # results are keyed by aggregate_id (the bounty)
        finally:
            stop.set()
            await asyncio.wait_for(run, 15)
    finally:
        await reader.stop()

    assert found is not None
    assert found["event_type"] == "ai.precheck_completed" and found["producer"] == "ai-service"
    assert found["payload"]["result"] == "pass"
    assert (found["payload"]["bounty_id"], found["payload"]["submission_id"]) == (bid, sid)
    assert found["aggregate_id"] == bid
    assert found["event_id"] == event_id("ai.precheck_completed", tid)
    assert validator.errors(found) == []
    assert engine.fatal is None
    assert engine.counts["completed"] == 1  # only our own task was handled

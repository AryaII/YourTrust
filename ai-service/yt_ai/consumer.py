"""Kafka worker for the `ai.tasks` topic (consumer group `ai-service`, events/topics.yaml).

Phase 0 skeleton: messages are parsed and validated against the contract schemas, then logged. Nothing is processed
and **no offset is committed** (enable_auto_commit=False and no commit call), so nothing is lost before agent D adds
the task handlers, the processed-task dedupe (at-least-once, idempotent on task_id) and the retry/DLQ path.
"""

from __future__ import annotations

import asyncio
import json
import logging
from collections.abc import Callable
from enum import StrEnum
from typing import Any, Protocol

from .config import Settings
from .events import AI_TASK_EVENTS, EventValidator
from .ns import NS

log = logging.getLogger(__name__)

TOPIC = "ai.tasks"
GROUP = "ai-service"


class Outcome(StrEnum):
    ACCEPTED = "accepted"  # valid ai.tasks event; would be processed
    INVALID = "invalid"  # not JSON, schema violation, or an event type that does not belong on ai.tasks


class _Message(Protocol):
    value: bytes | None
    offset: int
    partition: int


class _Consumer(Protocol):
    async def start(self) -> None: ...
    async def stop(self) -> None: ...
    async def getmany(self, *partitions: Any, timeout_ms: int = 0) -> dict[Any, list[Any]]: ...


def handle(raw: bytes | None, validator: EventValidator) -> tuple[Outcome, str]:
    """Classify one message. Pure: no I/O, so it is unit-tested without Kafka. Returns (outcome, reason)."""
    if raw is None:
        return Outcome.INVALID, "empty message"
    try:
        event = json.loads(raw)
    except (UnicodeDecodeError, json.JSONDecodeError):
        return Outcome.INVALID, "not JSON"
    if not isinstance(event, dict):
        return Outcome.INVALID, "not an object"
    errs = validator.errors(event)
    if errs:
        return Outcome.INVALID, "schema: " + errs[0]
    if event.get("event_type") not in AI_TASK_EVENTS:
        return Outcome.INVALID, f"event type {event.get('event_type')} does not belong on {TOPIC}"
    return Outcome.ACCEPTED, str(event["event_type"])


def _default_factory(s: Settings) -> _Consumer:
    from aiokafka import AIOKafkaConsumer  # imported lazily so unit tests never touch Kafka

    ns = NS(s.ns)
    consumer: _Consumer = AIOKafkaConsumer(
        ns.topic(TOPIC),
        bootstrap_servers=",".join(s.kafka_brokers),
        group_id=ns.group(GROUP),
        enable_auto_commit=False,
        auto_offset_reset="earliest",
    )
    return consumer


class TaskConsumer:
    def __init__(
        self,
        settings: Settings,
        validator: EventValidator,
        factory: Callable[[Settings], _Consumer] = _default_factory,
    ) -> None:
        self._s = settings
        self._validator = validator
        self._factory = factory
        self.running = False
        self.counts: dict[Outcome, int] = {o: 0 for o in Outcome}

    async def run(self, stop: asyncio.Event) -> None:
        consumer = self._factory(self._s)
        await consumer.start()
        self.running = True
        log.info("consumer started", extra={"topic": NS(self._s.ns).topic(TOPIC)})
        try:
            while not stop.is_set():
                batches = await consumer.getmany(timeout_ms=500)
                for msgs in batches.values():
                    for m in msgs:
                        outcome, reason = handle(m.value, self._validator)
                        self.counts[outcome] += 1
                        log.info(
                            "ai.tasks message",
                            extra={
                                "outcome": str(outcome),
                                "reason": reason,
                                "partition": m.partition,
                                "offset": m.offset,
                            },
                        )
                # Phase 0: no commit (the brief: "acks nothing yet").
        finally:
            self.running = False
            await consumer.stop()

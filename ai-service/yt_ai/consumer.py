"""Kafka input side for the `ai.tasks` topic (consumer group `ai-service`, events/topics.yaml).

`parse` classifies one message without I/O; `default_consumer_factory` builds the aiokafka consumer. Processing,
commits, retry and DLQ live in `engine.py`. Reasons are fixed categories, never message content: a schema error
message can quote the offending value, and the value is untrusted.
"""

from __future__ import annotations

import json
from collections.abc import Awaitable, Callable, Sequence
from enum import StrEnum
from typing import Any, Protocol

from .config import Settings
from .events import AI_TASK_EVENTS, EventValidator
from .ns import NS

TOPIC = "ai.tasks"
GROUP = "ai-service"
DLQ_SUFFIX = ".dlq"  # events/topics.yaml defaults.dlq_suffix


class Outcome(StrEnum):
    ACCEPTED = "accepted"  # valid ai.tasks event
    INVALID = "invalid"  # empty, not JSON, schema violation, or an event type that does not belong on ai.tasks


class Message(Protocol):
    """The fields of aiokafka's ConsumerRecord that the engine uses."""

    topic: str
    partition: int
    offset: int
    key: bytes | None
    value: bytes | None
    headers: Sequence[tuple[str, bytes]]


class Consumer(Protocol):
    async def start(self) -> None: ...
    async def stop(self) -> None: ...
    async def getmany(
        self, *partitions: Any, timeout_ms: int = 0, max_records: int | None = None
    ) -> dict[Any, list[Any]]: ...
    async def commit(self, offsets: dict[Any, int]) -> None: ...


OnRevoked = Callable[[set[Any]], Awaitable[None]]
ConsumerFactory = Callable[[Settings, OnRevoked], Consumer]


def parse(raw: bytes | None, validator: EventValidator) -> tuple[dict[str, Any] | None, str]:
    """Return (event, event_type) for a valid task, or (None, reason category) for anything else. Pure."""
    if not raw:
        return None, "empty"
    try:
        event = json.loads(raw)
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None, "not_json"
    if not isinstance(event, dict):
        return None, "not_object"
    if validator.errors(event):
        return None, "schema"
    if event.get("event_type") not in AI_TASK_EVENTS:
        return None, "wrong_topic"
    return event, str(event["event_type"])


def handle(raw: bytes | None, validator: EventValidator) -> tuple[Outcome, str]:
    """Classify one message: (ACCEPTED, event_type) or (INVALID, reason category)."""
    event, reason = parse(raw, validator)
    return (Outcome.ACCEPTED if event is not None else Outcome.INVALID), reason


def default_consumer_factory(s: Settings, on_revoked: OnRevoked) -> Consumer:
    from aiokafka import AIOKafkaConsumer  # imported lazily so unit tests never touch Kafka
    from aiokafka.abc import ConsumerRebalanceListener

    class _Listener(ConsumerRebalanceListener):  # type: ignore[misc]  # aiokafka ships no type hints
        async def on_partitions_revoked(self, revoked: Any) -> None:
            await on_revoked(set(revoked))

        async def on_partitions_assigned(self, assigned: Any) -> None:
            return None

    ns = NS(s.ns)
    consumer: Consumer = AIOKafkaConsumer(
        bootstrap_servers=",".join(s.kafka_brokers),
        group_id=ns.group(GROUP),
        enable_auto_commit=False,  # the engine commits a watermark after each result is published
        auto_offset_reset="earliest",
    )
    consumer.subscribe([ns.topic(TOPIC)], listener=_Listener())  # type: ignore[attr-defined]
    return consumer

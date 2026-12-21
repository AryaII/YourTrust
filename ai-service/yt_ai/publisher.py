"""Outgoing Kafka messages (results on `ai.results`, dead letters on `ai.tasks.dlq`)."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Protocol

from .config import Settings

Headers = tuple[tuple[str, bytes], ...]


class PublishError(Exception):
    """The broker did not acknowledge a message. The engine stops without committing past that message."""


@dataclass(frozen=True)
class OutMessage:
    topic: str  # already namespaced
    key: bytes | None
    value: bytes | None
    headers: Headers = ()


class Publisher(Protocol):
    async def start(self) -> None: ...
    async def stop(self) -> None: ...

    async def send(self, msg: OutMessage) -> None:
        """Return only after the broker acknowledged the message; raise PublishError otherwise."""


class KafkaPublisher:
    """aiokafka producer with acks=all and idempotence, so a broker-side retry does not duplicate a message."""

    def __init__(self, settings: Settings) -> None:
        self._s = settings
        self._p: Any = None

    async def start(self) -> None:
        from aiokafka import AIOKafkaProducer  # lazy: unit tests never touch Kafka

        self._p = AIOKafkaProducer(
            bootstrap_servers=",".join(self._s.kafka_brokers), acks="all", enable_idempotence=True
        )
        await self._p.start()

    async def stop(self) -> None:
        if self._p is not None:
            await self._p.stop()
            self._p = None

    async def send(self, msg: OutMessage) -> None:
        if self._p is None:
            raise PublishError("producer not started")
        try:
            await self._p.send_and_wait(msg.topic, value=msg.value, key=msg.key, headers=list(msg.headers))
        except Exception as e:  # aiokafka raises several KafkaError subclasses; all mean "not acknowledged"
            raise PublishError(type(e).__name__) from e


class MemoryPublisher:
    """Test double. `fail_on` makes every send to that topic raise PublishError."""

    def __init__(self, fail_on: frozenset[str] = frozenset()) -> None:
        self.sent: list[OutMessage] = []
        self.fail_on = fail_on
        self.started = self.stopped = False

    async def start(self) -> None:
        self.started = True

    async def stop(self) -> None:
        self.stopped = True

    async def send(self, msg: OutMessage) -> None:
        if msg.topic in self.fail_on:
            raise PublishError("fake broker down")
        self.sent.append(msg)

    def on(self, topic: str) -> list[OutMessage]:
        return [m for m in self.sent if m.topic == topic]

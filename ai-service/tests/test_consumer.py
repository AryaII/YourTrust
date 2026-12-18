from __future__ import annotations

import asyncio
import copy
import json
from dataclasses import dataclass
from typing import Any

import pytest

from yt_ai.config import Settings
from yt_ai.consumer import Outcome, TaskConsumer, handle
from yt_ai.events import AI_TASK_EVENTS, EventValidator
from yt_ai.ns import NS

from .conftest import SCHEMAS


@pytest.mark.parametrize("event_type", sorted(AI_TASK_EVENTS))
def test_contract_examples_are_accepted(
    event_type: str, validator: EventValidator, domain_examples: dict[str, Any]
) -> None:
    raw = json.dumps(domain_examples[event_type]).encode()
    assert handle(raw, validator) == (Outcome.ACCEPTED, event_type)


def test_event_from_another_topic_is_invalid(validator: EventValidator, domain_examples: dict[str, Any]) -> None:
    raw = json.dumps(domain_examples["bounty.published"]).encode()
    outcome, reason = handle(raw, validator)
    assert outcome is Outcome.INVALID and "does not belong" in reason


def test_schema_violation_is_invalid(validator: EventValidator, domain_examples: dict[str, Any]) -> None:
    ev = copy.deepcopy(domain_examples["ai.summary_requested"])
    ev["payload"]["unexpected"] = 1
    assert handle(json.dumps(ev).encode(), validator)[0] is Outcome.INVALID


@pytest.mark.parametrize("raw", [None, b"", b"not json", b"\xff\xfe", b"[1,2]"])
def test_garbage_is_invalid(raw: bytes | None, validator: EventValidator) -> None:
    assert handle(raw, validator)[0] is Outcome.INVALID


@dataclass
class Msg:
    value: bytes | None
    offset: int
    partition: int = 0


class FakeKafka:
    """Stands in for AIOKafkaConsumer; records whether anything was committed."""

    def __init__(self, msgs: list[Msg], stop: asyncio.Event) -> None:
        self.msgs, self.stop_event = msgs, stop
        self.started = self.stopped = False
        self.committed = False

    async def start(self) -> None:
        self.started = True

    async def stop(self) -> None:
        self.stopped = True

    async def getmany(self, *partitions: Any, timeout_ms: int = 0) -> dict[Any, list[Any]]:
        batch, self.msgs = self.msgs, []
        if not batch:
            self.stop_event.set()
        return {"tp": batch}

    async def commit(self) -> None:  # must never be called in phase 0
        self.committed = True


def test_run_loop_validates_and_commits_nothing(validator: EventValidator, domain_examples: dict[str, Any]) -> None:
    stop = asyncio.Event()
    good = json.dumps(domain_examples["ai.precheck_requested"]).encode()
    fake = FakeKafka([Msg(good, 0), Msg(b"junk", 1)], stop)
    c = TaskConsumer(Settings(schema_dir=SCHEMAS), validator, factory=lambda _s: fake)
    asyncio.run(c.run(stop))
    assert c.counts == {Outcome.ACCEPTED: 1, Outcome.INVALID: 1}
    assert fake.started and fake.stopped and not fake.committed
    assert c.running is False


def test_ns_names() -> None:
    a1, none = NS("a1"), NS()
    assert a1.topic("ai.tasks") == "a1.ai.tasks" and none.topic("ai.tasks") == "ai.tasks"
    assert a1.group("ai-service") == "a1.ai-service"
    assert a1.redis_key("ai", "budget") == "yt:a1:ai:budget" and none.redis_key("ai") == "yt:ai"
    assert a1.index("yt_claims") == "a1_yt_claims" and a1.bucket("yt-materials") == "a1-yt-materials"

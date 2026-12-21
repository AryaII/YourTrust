from __future__ import annotations

import copy
import json
from typing import Any

import pytest

from yt_ai.consumer import Outcome, handle
from yt_ai.events import AI_TASK_EVENTS, EventValidator
from yt_ai.ns import NS


@pytest.mark.parametrize("event_type", sorted(AI_TASK_EVENTS))
def test_contract_examples_are_accepted(
    event_type: str, validator: EventValidator, domain_examples: dict[str, Any]
) -> None:
    raw = json.dumps(domain_examples[event_type]).encode()
    assert handle(raw, validator) == (Outcome.ACCEPTED, event_type)


def test_event_from_another_topic_is_invalid(validator: EventValidator, domain_examples: dict[str, Any]) -> None:
    raw = json.dumps(domain_examples["bounty.published"]).encode()
    assert handle(raw, validator) == (Outcome.INVALID, "wrong_topic")


def test_schema_violation_is_invalid(validator: EventValidator, domain_examples: dict[str, Any]) -> None:
    ev = copy.deepcopy(domain_examples["ai.summary_requested"])
    ev["payload"]["unexpected"] = 1
    ev["payload"]["secret_looking_value"] = "do-not-echo-me"
    outcome, reason = handle(json.dumps(ev).encode(), validator)
    # the reason is a fixed category: a schema error message may quote untrusted content, which must not be logged
    assert (outcome, reason) == (Outcome.INVALID, "schema") and "do-not-echo-me" not in reason


@pytest.mark.parametrize("raw", [None, b"", b"not json", b"\xff\xfe", b"[1,2]"])
def test_garbage_is_invalid(raw: bytes | None, validator: EventValidator) -> None:
    assert handle(raw, validator)[0] is Outcome.INVALID


def test_ns_names() -> None:
    a1, none = NS("a1"), NS()
    assert a1.topic("ai.tasks") == "a1.ai.tasks" and none.topic("ai.tasks") == "ai.tasks"
    assert a1.group("ai-service") == "a1.ai-service"
    assert a1.redis_key("ai", "budget") == "yt:a1:ai:budget" and none.redis_key("ai") == "yt:ai"
    assert a1.index("yt_claims") == "a1_yt_claims" and a1.bucket("yt-materials") == "a1-yt-materials"

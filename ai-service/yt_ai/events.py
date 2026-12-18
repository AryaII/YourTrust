"""Validation of Kafka messages against the contract schemas in events/schemas/ (owner-only; read, never copied)."""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from jsonschema import Draft202012Validator
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012

# Event types carried by ai.tasks (events/topics.yaml).
AI_TASK_EVENTS = frozenset(
    {"ai.precheck_requested", "ai.summary_requested", "ai.verify_requested", "ai.screen_requested"}
)


class EventValidator:
    """Validates domain events (envelope + payload) with events/schemas/domain-events.v1.json."""

    def __init__(self, schema_dir: Path) -> None:
        def load(name: str) -> dict[str, Any]:
            with (schema_dir / name).open(encoding="utf-8") as f:
                doc: dict[str, Any] = json.load(f)
            return doc

        env, dom = load("envelope.v1.json"), load("domain-events.v1.json")
        resources = [(s["$id"], Resource.from_contents(s, DRAFT202012)) for s in (env, dom)]
        resources.append(("envelope.v1.json", Resource.from_contents(env, DRAFT202012)))
        self._validator = Draft202012Validator(dom, registry=Registry().with_resources(resources))

    def errors(self, event: Any) -> list[str]:
        """Return validation messages (empty list = valid)."""
        return [e.message[:200] for e in self._validator.iter_errors(event)]

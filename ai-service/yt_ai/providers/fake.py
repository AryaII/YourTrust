"""Deterministic provider for tests and local development: no network, same input -> same output."""

from __future__ import annotations

import hashlib
import json
from collections.abc import Mapping
from typing import Any

from .base import CompletionRequest, CompletionResult, Provider


class FakeProvider(Provider):
    name = "fake"

    def __init__(self, canned: Mapping[str, dict[str, Any]] | None = None, model: str = "fake-1") -> None:
        """`canned` maps a task name to the output returned for it; other tasks get a digest of the input."""
        self._canned = dict(canned or {})
        self._model = model
        self.calls: list[CompletionRequest] = []

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        self.calls.append(req)
        payload = json.dumps({"i": req.instructions, "d": req.data}, sort_keys=True, ensure_ascii=False)
        if req.task in self._canned:
            output = dict(self._canned[req.task])
        else:
            output = {"task": req.task, "digest": hashlib.sha256(payload.encode()).hexdigest()[:16]}
        raw = json.dumps(output, sort_keys=True, ensure_ascii=False)
        return CompletionResult(
            output=output, model=self._model, tokens_in=len(payload.split()), tokens_out=len(raw.split()), raw=raw
        )

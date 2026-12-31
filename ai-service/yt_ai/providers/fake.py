"""Deterministic provider for tests and local development: no network, same input -> same output.

Besides `canned` outputs it takes an ordered `script`, one step per call: `Reply` (any dict, including `{}`, wrong
types and extra keys, with chosen token counts), `Fail` (raises ProviderError: an outage or an error that counts)
and `Wait` (blocks on an event, then runs its next step). When the script is used up, calls fall back to the
canned/digest behaviour.
How a real provider maps model text that is not JSON to `output` is decided when real providers are written.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
from collections import deque
from collections.abc import Callable, Iterable, Mapping
from dataclasses import dataclass, field
from typing import Any

from .base import CompletionRequest, CompletionResult, Provider, ProviderError


@dataclass(frozen=True)
class Reply:
    output: dict[str, Any]
    tokens_in: int = 10
    tokens_out: int = 5
    model: str | None = None  # None = the provider's model


@dataclass(frozen=True)
class Fail:
    """Raises ProviderError. Plain = an error that counts (for example a rejected key); with `status` 502/503/504, or
    429/500 (from the model provider, CI-D-020 (1)), or a `cause` such as ConnectionRefusedError it is an outage
    (`yt_ai.retry.infrastructure_cause`)."""

    message: str = "fake provider failure"
    status: int | None = None
    cause: Callable[[], BaseException] | None = None  # an exception class or a factory, e.g. lambda: ReadTimeout("x")


@dataclass(frozen=True)
class Wait:
    gate: asyncio.Event
    then: Reply | Fail = field(default_factory=lambda: Fail("fake provider timed out"))


Step = Reply | Fail | Wait
# A canned answer: a fixed dict, or a function of the request (so a fake can answer about the data it was given).
Canned = dict[str, Any] | Callable[[CompletionRequest], dict[str, Any]]


class FakeProvider(Provider):
    name = "fake"

    def __init__(
        self,
        canned: Mapping[str, Canned] | None = None,
        model: str = "fake-1",
        script: Iterable[Step] | None = None,
        record_calls: bool = True,
    ) -> None:
        """`canned` maps a task name to the output returned for it (a dict, or a function of the request); other tasks
        get a digest of the input."""
        self._canned = dict(canned or {})
        self._model = model
        self._script: deque[Step] = deque(script or ())
        self.calls: list[CompletionRequest] = []
        self._record = record_calls  # the app's instance does not record: `calls` would grow and hold user text

    def push(self, *steps: Step) -> None:
        self._script.extend(steps)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        if self._record:
            self.calls.append(req)
        step: Step | None = self._script.popleft() if self._script else None
        if isinstance(step, Wait):
            await step.gate.wait()
            step = step.then
        if isinstance(step, Fail):
            raise ProviderError(step.message, status=step.status) from (step.cause() if step.cause else None)
        if isinstance(step, Reply):
            raw = json.dumps(step.output, sort_keys=True, ensure_ascii=False)
            return CompletionResult(
                output=step.output,
                model=step.model or self._model,
                tokens_in=step.tokens_in,
                tokens_out=step.tokens_out,
                raw=raw,
            )
        payload = json.dumps({"i": req.instructions, "d": req.data}, sort_keys=True, ensure_ascii=False)
        if req.task in self._canned:
            answer = self._canned[req.task]
            output = answer(req) if callable(answer) else dict(answer)
        else:
            output = {"task": req.task, "digest": hashlib.sha256(payload.encode()).hexdigest()[:16]}
        raw = json.dumps(output, sort_keys=True, ensure_ascii=False)
        return CompletionResult(
            output=output, model=self._model, tokens_in=len(payload.split()), tokens_out=len(raw.split()), raw=raw
        )

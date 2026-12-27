"""Deterministic search provider for tests and local development: no network.

`canned` maps a normalised query to its hits; other queries get `default` (no hits unless given). An ordered `script`
overrides that per call: `Hits` (any list, including bad URLs and duplicates, to test `clean_hits`), `Fail` (raises
SearchError) and `Wait` (blocks on an event, then runs its next step).
"""

from __future__ import annotations

import asyncio
from collections import deque
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass, field

from .base import SearchError, SearchHit, SearchProvider


@dataclass(frozen=True)
class Hits:
    hits: Sequence[SearchHit]


@dataclass(frozen=True)
class Fail:
    message: str = "fake search failure"


@dataclass(frozen=True)
class Wait:
    gate: asyncio.Event
    then: Hits | Fail = field(default_factory=lambda: Hits(()))


Step = Hits | Fail | Wait


class FakeSearchProvider(SearchProvider):
    def __init__(
        self,
        canned: Mapping[str, Sequence[SearchHit]] | None = None,
        script: Iterable[Step] | None = None,
        name: str = "fake",
        ready: bool = True,
        default: Sequence[SearchHit] = (),
    ) -> None:
        self.name = name
        self._canned = {k: list(v) for k, v in (canned or {}).items()}
        self._script: deque[Step] = deque(script or ())
        self._ready = ready
        self._default = list(default)  # the hits of a query that is not in `canned`
        self.calls: list[tuple[str, int]] = []

    def push(self, *steps: Step) -> None:
        self._script.extend(steps)

    def ready(self) -> bool:
        return self._ready

    async def search(self, query: str, max_results: int) -> list[SearchHit]:
        self.calls.append((query, max_results))
        step: Step | None = self._script.popleft() if self._script else None
        if isinstance(step, Wait):
            await step.gate.wait()
            step = step.then
        if isinstance(step, Fail):
            raise SearchError(step.message)
        if isinstance(step, Hits):
            return list(step.hits)
        return list(self._canned.get(query, self._default))

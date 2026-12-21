"""Search router: per-task limit, 24 h cache, single flight, timeout, primary then fallback (architecture §10.4).

- `SearchRouter.session(task_id)` gives one task its own counter (`max_per_task`, YT_AI_SEARCH_MAX_PER_TASK).
  Every search the task asks for counts, cache hits included, so the limit (5 per task) also bounds the length of
  an agent loop; the 6th search raises SearchLimitExceeded without calling anything. A failed search counts too,
  so a loop cannot retry forever.
- Cache: key = normalised, case-folded query plus `max_results`; entries live `cache_ttl_s` (24 h) and the least
  recently used entry goes when `cache_size` is reached. Empty answers are cached; failures are not.
  The cache is in memory and per process (lost on restart, not shared between instances).
- Single flight: concurrent identical searches share one provider call; the followers' answer is marked `cached`.
- Fallback: a primary that is not configured (`ready()` false), raises SearchError or times out is skipped and the
  fallback is asked. An empty answer is an answer: no fallback (it would cost a second search for nothing).
  Neither answers -> SearchUnavailable; the caller degrades (for the verify agent: stop and fail the task).
- Logs carry the task id, provider, outcome, hit count, query length and latency, never the query or hit text.
"""

from __future__ import annotations

import asyncio
import logging
from collections import OrderedDict
from collections.abc import Callable
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta

from .base import (
    SearchError,
    SearchHit,
    SearchLimitExceeded,
    SearchProvider,
    SearchUnavailable,
    clean_hits,
    normalise_query,
)

log = logging.getLogger(__name__)
Clock = Callable[[], datetime]


def utc_now() -> datetime:
    return datetime.now(UTC)


@dataclass(frozen=True)
class SearchResponse:
    hits: tuple[SearchHit, ...]
    provider: str  # the provider that answered (for a cache hit: the one that answered first)
    cached: bool


@dataclass(frozen=True)
class _Entry:
    hits: tuple[SearchHit, ...]
    provider: str
    expires: datetime


class SearchCache:
    """TTL plus LRU, in memory. Not thread-safe; used from one event loop."""

    def __init__(self, ttl_s: float, size: int, clock: Clock) -> None:
        self._ttl = timedelta(seconds=ttl_s)
        self._size = size
        self._clock = clock
        self._d: OrderedDict[tuple[str, int], _Entry] = OrderedDict()

    def __len__(self) -> int:
        return len(self._d)

    def get(self, key: tuple[str, int]) -> _Entry | None:
        e = self._d.get(key)
        if e is None:
            return None
        if self._clock() >= e.expires:
            del self._d[key]
            return None
        self._d.move_to_end(key)
        return e

    def put(self, key: tuple[str, int], hits: tuple[SearchHit, ...], provider: str) -> None:
        if self._size <= 0 or self._ttl <= timedelta(0):
            return
        self._d[key] = _Entry(hits, provider, self._clock() + self._ttl)
        self._d.move_to_end(key)
        while len(self._d) > self._size:
            self._d.popitem(last=False)


class SearchRouter:
    def __init__(
        self,
        primary: SearchProvider,
        fallback: SearchProvider | None = None,
        *,
        max_results: int = 5,
        max_per_task: int = 5,
        timeout_s: float = 8.0,
        grace_s: float = 2.0,  # wait_for(timeout_s + grace): the provider's own timeout should fire first
        cache_ttl_s: float = 86_400.0,
        cache_size: int = 1000,
        clock: Clock = utc_now,
    ) -> None:
        if fallback is not None and fallback is primary:
            raise ValueError("search fallback must differ from the primary")
        self.primary = primary
        self.fallback = fallback
        self.max_results = max_results
        self.max_per_task = max_per_task
        self._timeout = timeout_s + grace_s
        self._clock = clock
        self.cache = SearchCache(cache_ttl_s, cache_size, clock)
        self._flights: dict[tuple[str, int], asyncio.Future[SearchResponse]] = {}

    def session(self, task_id: str, limit: int | None = None) -> SearchSession:
        return SearchSession(self, task_id, self.max_per_task if limit is None else limit)

    def _log(self, task_id: str, outcome: str, query: str, **extra: object) -> None:
        level = logging.WARNING if outcome in ("error", "timeout", "unavailable", "limit") else logging.INFO
        log.log(level, "search", extra={"task_id": task_id, "outcome": outcome, "query_chars": len(query), **extra})

    async def _search(self, task_id: str, query: str) -> SearchResponse:
        key = (query.casefold(), self.max_results)
        hit = self.cache.get(key)
        if hit is not None:
            self._log(task_id, "cache_hit", query, provider=hit.provider, hits=len(hit.hits))
            return SearchResponse(hit.hits, hit.provider, cached=True)
        flight = self._flights.get(key)
        if flight is not None:  # the same search is running for another caller: share its answer
            res = await asyncio.shield(flight)
            self._log(task_id, "shared", query, provider=res.provider, hits=len(res.hits))
            return SearchResponse(res.hits, res.provider, cached=True)
        fut: asyncio.Future[SearchResponse] = asyncio.get_running_loop().create_future()
        self._flights[key] = fut
        try:
            res = await self._fetch(task_id, query)
        except BaseException as e:
            # Followers must not see the leader's cancellation as their own; they get SearchUnavailable instead.
            fut.set_exception(e if isinstance(e, Exception) else SearchUnavailable("search cancelled"))
            fut.exception()  # mark retrieved: no "exception was never retrieved" warning without followers
            raise
        else:
            self.cache.put(key, res.hits, res.provider)
            fut.set_result(res)
            return res
        finally:
            del self._flights[key]

    async def _fetch(self, task_id: str, query: str) -> SearchResponse:
        for p in (self.primary, self.fallback):
            if p is None:
                continue
            if not p.ready():
                self._log(task_id, "not_ready", query, provider=p.name)
                continue
            started = self._clock()
            try:
                raw = await asyncio.wait_for(p.search(query, self.max_results), timeout=self._timeout)
            except TimeoutError:
                self._log(task_id, "timeout", query, provider=p.name)
                continue
            except SearchError as e:
                self._log(task_id, "error", query, provider=p.name, error_type=type(e).__name__)
                continue
            hits = tuple(clean_hits(raw, self.max_results))
            ms = int((self._clock() - started).total_seconds() * 1000)
            self._log(
                task_id, "ok", query, provider=p.name, hits=len(hits), dropped=len(raw) - len(hits), latency_ms=ms
            )
            return SearchResponse(hits, p.name, cached=False)
        self._log(task_id, "unavailable", query)
        raise SearchUnavailable("no search provider answered")


class SearchSession:
    """The searches of one task. Not shared between tasks."""

    def __init__(self, router: SearchRouter, task_id: str, limit: int) -> None:
        self._router = router
        self.task_id = task_id
        self.limit = limit
        self.used = 0

    async def search(self, query: str) -> SearchResponse:
        """Raises ValueError (bad query, not counted), SearchLimitExceeded (no call) or SearchUnavailable."""
        q = normalise_query(query)
        if self.used >= self.limit:
            self._router._log(self.task_id, "limit", q, used=self.used, limit=self.limit)
            raise SearchLimitExceeded(f"at most {self.limit} searches per task")
        self.used += 1  # counted before the await, so concurrent calls of one task cannot pass the limit
        return await self._router._search(self.task_id, q)

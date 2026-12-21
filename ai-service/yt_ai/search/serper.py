"""Serper (fallback search, architecture §10.4). Stub: it never calls the network.

The real client is an `HttpSearchProvider` with a Serper `Wire`; it is written when the owner supervises real vendor
calls (docs/phase1-a3-brief.md "Out of scope").
"""

from __future__ import annotations

from .base import SearchError, SearchHit, SearchProvider


class SerperSearchProvider(SearchProvider):
    name = "serper"

    def __init__(self, api_key: str) -> None:
        self._api_key = api_key

    def ready(self) -> bool:
        return bool(self._api_key)

    async def search(self, query: str, max_results: int) -> list[SearchHit]:
        raise SearchError("serper search provider is not implemented yet (stub)")

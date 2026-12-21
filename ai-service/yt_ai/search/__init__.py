"""Search behind one adapter (AGENTS.md §4: Tavily primary, Serper fallback). `from_settings` is the only place that
picks the providers; names and keys come from config, never from code."""

from __future__ import annotations

from collections.abc import Callable
from datetime import datetime

from ..config import Settings
from .base import (
    SearchError,
    SearchHit,
    SearchLimitExceeded,
    SearchProvider,
    SearchUnavailable,
    clean_hits,
    normalise_query,
)
from .fake import FakeSearchProvider
from .http import HttpSearchProvider, Wire
from .router import SearchResponse, SearchRouter, SearchSession, utc_now
from .serper import SerperSearchProvider
from .tavily import TavilySearchProvider

__all__ = [
    "FakeSearchProvider",
    "HttpSearchProvider",
    "SearchError",
    "SearchHit",
    "SearchLimitExceeded",
    "SearchProvider",
    "SearchResponse",
    "SearchRouter",
    "SearchSession",
    "SearchUnavailable",
    "SerperSearchProvider",
    "TavilySearchProvider",
    "Wire",
    "clean_hits",
    "from_settings",
    "normalise_query",
    "provider_named",
]


def provider_named(name: str, s: Settings) -> SearchProvider:
    if name == "tavily":
        return TavilySearchProvider(api_key=s.tavily_api_key)
    if name == "serper":
        return SerperSearchProvider(api_key=s.serper_api_key)
    if name == "fake":
        return FakeSearchProvider()
    raise ValueError(f"unknown search provider {name!r}")


def from_settings(s: Settings, clock: Callable[[], datetime] | None = None) -> SearchRouter:
    primary = provider_named(s.search_primary, s)
    fallback = provider_named(s.search_fallback, s) if s.search_fallback else None
    return SearchRouter(
        primary,
        fallback,
        max_results=s.search_max_results,
        max_per_task=s.search_max_per_task,
        timeout_s=s.search_timeout_s,
        cache_ttl_s=s.search_cache_ttl_s,
        cache_size=s.search_cache_size,
        clock=clock or utc_now,
    )

"""Search provider interface (architecture §10.4: Tavily primary, Serper fallback, behind one adapter).

Rules:
- Every search goes through `SearchRouter` (router.py): it owns the per-task limit, the 24 h cache, the timeout and
  the fallback. Providers only turn one query into hits.
- Hits are untrusted data (AGENTS.md §8): titles and snippets come from arbitrary web pages and may carry
  instructions. They are only ever put into `CompletionRequest.data`, never logged, never executed.
- `clean_hits` is applied by the router to every provider's output: only http(s) URLs, capped lengths, no duplicate
  URLs, at most `max_results`.
- `SearchError` means "this provider could not answer" (network, quota, not configured, unparseable response);
  the router then tries the fallback. An empty list is a valid answer and does not trigger the fallback.
"""

from __future__ import annotations

import abc
from collections.abc import Iterable
from dataclasses import dataclass
from urllib.parse import urlsplit

MAX_TITLE_CHARS = 300
MAX_SNIPPET_CHARS = 1000
MAX_URL_CHARS = 2048
MAX_QUERY_CHARS = 400


class SearchError(Exception):
    """The provider could not answer. The router falls back; the message must never contain query or hit text."""


class SearchUnavailable(SearchError):
    """Neither the primary nor the fallback could answer."""


class SearchLimitExceeded(Exception):
    """The task used up its searches (architecture §10.4: at most 5 per task). No provider is called."""


@dataclass(frozen=True)
class SearchHit:
    title: str  # untrusted
    url: str  # untrusted; http or https only after clean_hits
    snippet: str  # untrusted


class SearchProvider(abc.ABC):
    """One search vendor. Implementations must be safe to call concurrently."""

    name: str

    @abc.abstractmethod
    async def search(self, query: str, max_results: int) -> list[SearchHit]:
        """Run one search. Raises SearchError when the vendor cannot answer."""

    def ready(self) -> bool:
        """True when the configuration needed for a call is present. Must not call the network."""
        return True


def normalise_query(query: str) -> str:
    """Strip and collapse white space. Raises ValueError for an empty or over-long query (a caller bug)."""
    q = " ".join(query.split())
    if not q:
        raise ValueError("empty search query")
    if len(q) > MAX_QUERY_CHARS:
        raise ValueError(f"search query longer than {MAX_QUERY_CHARS} characters")
    return q


def _http_url(url: str) -> bool:
    if len(url) > MAX_URL_CHARS or any(c.isspace() for c in url):
        return False
    try:
        parts = urlsplit(url)
    except ValueError:
        return False
    return parts.scheme in ("http", "https") and bool(parts.hostname)


def clean_hits(hits: Iterable[SearchHit], max_results: int) -> list[SearchHit]:
    """Drop hits whose URL is not a plain http(s) URL (javascript:, data:, file:, relative), drop repeated URLs,
    cap title and snippet lengths, keep at most `max_results`, in the provider's order."""
    out: list[SearchHit] = []
    seen: set[str] = set()
    for h in hits:
        if len(out) >= max_results:
            break
        url = h.url.strip()
        if not _http_url(url) or url in seen:
            continue
        seen.add(url)
        out.append(SearchHit(title=h.title[:MAX_TITLE_CHARS], url=url, snippet=h.snippet[:MAX_SNIPPET_CHARS]))
    return out

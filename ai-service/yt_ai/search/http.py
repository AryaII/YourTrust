"""Vendor-neutral HTTP mechanics for search providers. The vendor wire format is NOT here.

`HttpSearchProvider` takes an injected `httpx.AsyncClient` and a `Wire` (how to build the vendor request and parse its
JSON). It owns what is the same for every vendor and can be tested offline with `httpx.MockTransport`:
- the timeout and transport errors -> SearchError;
- HTTP status: 2xx parsed; 401/403 -> SearchError "rejected" (bad key); 429 and 5xx -> SearchError (the router falls
  back); every other status -> SearchError;
- a response body over `max_body_bytes`, not JSON, or that the wire cannot parse -> SearchError;
- the API key goes only into the request the wire builds, never into an error message or a log.

The Tavily and Serper wires are not written (docs/phase1-a3-brief.md "Out of scope": their formats cannot be checked
offline). `tavily.py` and `serper.py` are stubs until the owner supervises the real clients.
"""

from __future__ import annotations

import json
import logging
from typing import Any, Protocol

import httpx

from .base import SearchError, SearchHit, SearchProvider

log = logging.getLogger(__name__)
MAX_BODY_BYTES = 1_000_000


class Wire(Protocol):
    def build(self, query: str, max_results: int, api_key: str) -> httpx.Request: ...

    def parse(self, body: Any) -> list[SearchHit]:
        """Map the decoded JSON body to hits. Raise ValueError (or KeyError/TypeError) when it has the wrong shape."""
        ...


class HttpSearchProvider(SearchProvider):
    def __init__(
        self,
        name: str,
        wire: Wire,
        api_key: str,
        client: httpx.AsyncClient,
        timeout_s: float = 8.0,
        max_body_bytes: int = MAX_BODY_BYTES,
    ) -> None:
        self.name = name
        self._wire = wire
        self._key = api_key
        self._client = client
        self._timeout = timeout_s
        self._max_body = max_body_bytes

    def ready(self) -> bool:
        return bool(self._key)

    async def search(self, query: str, max_results: int) -> list[SearchHit]:
        if not self._key:
            raise SearchError(f"{self.name}: not configured")
        req = self._wire.build(query, max_results, self._key)
        req.extensions["timeout"] = httpx.Timeout(self._timeout).as_dict()
        try:
            # Never follow redirects, whatever the injected client says: a 307/308 would resend the key (header or
            # body) to another host. A 3xx is a SearchError like any other non-2xx.
            resp = await self._client.send(req, stream=True, follow_redirects=False)
        except httpx.TimeoutException:
            raise SearchError(f"{self.name}: timeout") from None
        except httpx.HTTPError as e:
            raise SearchError(f"{self.name}: transport error {type(e).__name__}") from None
        try:
            status = resp.status_code
            if status in (401, 403):
                raise SearchError(f"{self.name}: rejected ({status})")
            if not 200 <= status < 300:
                raise SearchError(f"{self.name}: http {status}")
            body = bytearray()
            async for chunk in resp.aiter_bytes():
                body.extend(chunk)
                if len(body) > self._max_body:
                    raise SearchError(f"{self.name}: response too large")
        except httpx.HTTPError as e:
            raise SearchError(f"{self.name}: transport error {type(e).__name__}") from None
        finally:
            await resp.aclose()
        try:
            return self._wire.parse(json.loads(body))
        except Exception:
            # Any decoder or wire failure (ValueError, KeyError, AttributeError, RecursionError on deep nesting...)
            # is "this provider could not answer", so the router falls back. Never include the body: untrusted text.
            raise SearchError(f"{self.name}: unparseable response") from None

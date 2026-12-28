"""HTTP client of the Go server's read-only internal API (`api/internal.openapi.yaml`, CI-D-001 (1)(2)).

Built from that file only:
- `precheck_input` -> `GET /internal/ai/precheck-input/{submission_id}`;
- `evidence` -> `GET /internal/ai/evidence/{claim_id}?evidence_hash=...` (the hash is echoed, never computed here);
- `verify_input` -> `GET /internal/ai/verify-input/{bounty_id}` (FR-BT-11, CI-D-015 (1)(2));
- header `X-Internal-Token` from `AI_SERVICE_TOKEN`; one request (send plus body) has a 5 s total timeout, and
  the connect phase has its own shorter limit (`CONNECT_TIMEOUT_S`), so the two are different errors (CI-D-006 (3)).

Answer mapping (the contract's client rules; the cases it does not name are docs/contract-issues.md CI-D-003):

- 200 that matches the response schema and echoes the requested ids: returned.
- 404, 409: ContentChanged -> `INPUT_UNAVAILABLE`, not retryable, no DLQ.
- 502, 503, 504, a connect timeout, connection refused or reset, DNS failure: ContentUnavailable that is an outage
  (`yt_ai.retry.infrastructure_cause`: the transport error is kept as `__context__`, the status as `status`):
  retried without limit, the partition waits (events/README.md rule 3).
- the 5 s total limit or an HTTP read timeout (the request was sent, so this request may be the slow one: rule 3),
  500 and other 5xx, 400, 401, any other status, a redirect; a 200 that is not JSON, too large, off-schema or about
  other ids: ContentUnavailable that counts: 3 retries, then `INPUT_UNAVAILABLE` retryable + DLQ. It is a config or
  server bug, so the task is replayable from the DLQ after the fix.

The response schemas below are copies of `components.schemas` of the contract (no YAML parser at run time; PyYAML
is not a dependency). tests/test_content_http.py loads the YAML and fails if a copy drifts from the file.

Never logged and never put in an exception message: the token, any response body (user text). Logged: the route
name, the HTTP status and the error type.
"""

from __future__ import annotations

import asyncio
import json
import logging
import re
from typing import Any

import httpx
from jsonschema import Draft202012Validator

from .content import (
    ContentChanged,
    ContentUnavailable,
    EvidenceItem,
    PrecheckInput,
    PrecheckItem,
    PreviousItem,
    VerifyInput,
)
from .retry import infrastructure_cause

log = logging.getLogger(__name__)

TIMEOUT_S = 5.0  # api/internal.openapi.yaml: "Client rules for ai-service: timeout 5 s"
# Opening the connection must end well inside the total, so a server that cannot be reached raises
# httpx.ConnectTimeout (an outage, not counted) and not our total deadline (counts). At most half the total.
CONNECT_TIMEOUT_S = 2.0
MAX_BODY_BYTES = 1_000_000  # largest valid PrecheckInput is about 33 kB of text; anything near 1 MB is a bug
TOKEN_HEADER = "X-Internal-Token"  # noqa: S105 (a header name, not a secret)
ULID_RE = re.compile(r"^[0-9A-HJKMNP-TV-Z]{26}$")
HASH_RE = re.compile(r"^[0-9a-f]{64}$")

_ULID: dict[str, Any] = {"type": "string", "pattern": "^[0-9A-HJKMNP-TV-Z]{26}$"}
_HASH: dict[str, Any] = {"type": "string", "pattern": "^[0-9a-f]{64}$"}

# components.schemas.PrecheckInput with `$ref`s inlined and descriptions left out.
PRECHECK_INPUT_SCHEMA: dict[str, Any] = {
    "type": "object",
    "additionalProperties": False,
    "required": ["bounty_id", "submission_id", "seq", "requirements", "items"],
    "properties": {
        "bounty_id": _ULID,
        "submission_id": _ULID,
        "seq": {"type": "integer", "minimum": 1, "maximum": 3},
        "requirements": {"type": "string", "minLength": 10, "maxLength": 500},
        "note": {"type": ["string", "null"], "maxLength": 1000},
        "items": {
            "type": "array",
            "minItems": 1,
            "maxItems": 10,
            "items": {
                "type": "object",
                "additionalProperties": False,
                "required": ["stance", "body", "material_count"],
                "properties": {
                    "stance": {"type": "string", "enum": ["support", "refute"]},
                    "body": {"type": "string", "minLength": 1, "maxLength": 1000},
                    "source_url": {"type": ["string", "null"], "maxLength": 2048},
                    "material_count": {"type": "integer", "minimum": 0, "maximum": 5},
                },
            },
        },
    },
}

# components.schemas.EvidenceSnapshot with `$ref`s inlined and descriptions left out.
EVIDENCE_SNAPSHOT_SCHEMA: dict[str, Any] = {
    "type": "object",
    "additionalProperties": False,
    "required": ["claim_id", "evidence_hash", "items"],
    "properties": {
        "claim_id": _ULID,
        "evidence_hash": _HASH,
        "items": {
            "type": "array",
            "items": {
                "type": "object",
                "additionalProperties": False,
                "required": ["evidence_id", "stance", "body"],
                "properties": {
                    "evidence_id": _ULID,
                    "stance": {"type": "string", "enum": ["support", "refute"]},
                    "body": {"type": "string", "minLength": 1, "maxLength": 1000},
                    "source_url": {"type": ["string", "null"], "maxLength": 2048},
                },
            },
        },
    },
}

# components.schemas.VerifyInput with `$ref`s inlined and descriptions left out.
VERIFY_INPUT_SCHEMA: dict[str, Any] = {
    "type": "object",
    "additionalProperties": False,
    "required": [
        "bounty_id",
        "claim_id",
        "claim_title",
        "claim_text",
        "requirements",
        "evidence_hash",
        "previous_items",
    ],
    "properties": {
        "bounty_id": _ULID,
        "claim_id": _ULID,
        "claim_title": {"type": "string", "minLength": 1, "maxLength": 200},
        "claim_text": {"type": ["string", "null"], "maxLength": 5000},
        "requirements": {"type": "string", "minLength": 10, "maxLength": 500},
        "evidence_hash": _HASH,
        "previous_items": {
            "type": "array",
            "maxItems": 10,
            "items": {
                "type": "object",
                "additionalProperties": False,
                "required": ["stance", "body", "source_url"],
                "properties": {
                    "stance": {"type": "string", "enum": ["support", "refute"]},
                    "body": {"type": "string", "minLength": 1, "maxLength": 1000},
                    "source_url": {"type": ["string", "null"], "maxLength": 2048},
                },
            },
        },
    },
}

VERIFY_PATH = "/internal/ai/verify-input/{bounty_id}"

_PRECHECK_V = Draft202012Validator(PRECHECK_INPUT_SCHEMA)
_EVIDENCE_V = Draft202012Validator(EVIDENCE_SNAPSHOT_SCHEMA)
_VERIFY_V = Draft202012Validator(VERIFY_INPUT_SCHEMA)


def _ints(*values: Any) -> bool:
    """JSON Schema accepts 2.0 as an "integer"; the dataclasses must hold real ints (bool is not one either)."""
    return all(type(v) is int for v in values)


def _log_failed(route: str, e: BaseException, **extra: Any) -> None:
    """An outage is DEBUG here: while a task waits on it, the engine logs one WARN per minute (events/README.md
    rule 3). Any other failure is a WARN on every try."""
    cause = infrastructure_cause(e)
    log.log(logging.DEBUG if cause else logging.WARNING, "content read failed", extra={"route": route, **extra})


class HttpContentSource:
    """`ContentSource` over the internal API. The `httpx.AsyncClient` is injected and owned by the caller (the app
    closes it on shutdown); its own settings (redirects, base URL) are not trusted: every request is built here."""

    def __init__(
        self,
        base_url: str,
        token: str,
        client: httpx.AsyncClient,
        timeout_s: float = TIMEOUT_S,
        max_body_bytes: int = MAX_BODY_BYTES,
    ) -> None:
        if not base_url or not token:
            raise ValueError("HttpContentSource needs a base URL and a token")
        self._base = base_url.rstrip("/")
        self._token = token
        self._client = client
        self._timeout = timeout_s
        self._http_timeout = httpx.Timeout(timeout_s, connect=min(CONNECT_TIMEOUT_S, timeout_s * 0.5))
        self._max_body = max_body_bytes

    async def precheck_input(self, bounty_id: str, submission_id: str) -> PrecheckInput:
        if not ULID_RE.match(submission_id):
            raise ContentChanged("submission id is not a ULID")  # nothing could ever serve it
        body = await self._get("precheck-input", f"/internal/ai/precheck-input/{submission_id}", {})
        counts = (i["material_count"] for i in body["items"]) if isinstance(body, dict) else ()
        if list(_PRECHECK_V.iter_errors(body)) or not _ints(body["seq"], *counts):
            raise self._bad("precheck-input", "schema")
        if body["submission_id"] != submission_id or body["bounty_id"] != bounty_id:
            raise self._bad("precheck-input", "ids")
        return PrecheckInput(
            bounty_id=body["bounty_id"],
            submission_id=body["submission_id"],
            seq=body["seq"],
            requirements=body["requirements"],
            note=body.get("note"),
            items=tuple(
                PrecheckItem(
                    stance=i["stance"],
                    body=i["body"],
                    source_url=i.get("source_url"),
                    material_count=i["material_count"],
                )
                for i in body["items"]
            ),
        )

    async def evidence(self, claim_id: str, evidence_hash: str) -> list[EvidenceItem]:
        if not ULID_RE.match(claim_id) or not HASH_RE.match(evidence_hash):
            raise ContentChanged("claim id or evidence hash has the wrong shape")
        path = f"/internal/ai/evidence/{claim_id}"
        body = await self._get("evidence", path, {"evidence_hash": evidence_hash})
        if list(_EVIDENCE_V.iter_errors(body)):
            raise self._bad("evidence", "schema")
        if body["claim_id"] != claim_id or body["evidence_hash"] != evidence_hash:
            raise self._bad("evidence", "ids")
        return [EvidenceItem(i["evidence_id"], i["stance"], i["body"], i.get("source_url")) for i in body["items"]]

    async def verify_input(self, bounty_id: str) -> VerifyInput:
        """FR-BT-11: the verifier's input. Answered for a bounty in any state; 404 (unknown id) is ContentChanged."""
        if not ULID_RE.match(bounty_id):
            raise ContentChanged("bounty id is not a ULID")  # nothing could ever serve it
        body = await self._get("verify-input", VERIFY_PATH.format(bounty_id=bounty_id), {})
        if list(_VERIFY_V.iter_errors(body)):
            raise self._bad("verify-input", "schema")
        if body["bounty_id"] != bounty_id:
            raise self._bad("verify-input", "ids")
        return VerifyInput(
            bounty_id=body["bounty_id"],
            claim_id=body["claim_id"],
            claim_title=body["claim_title"],
            requirements=body["requirements"],
            evidence_hash=body["evidence_hash"],
            claim_text=body["claim_text"],
            previous_items=tuple(
                PreviousItem(stance=i["stance"], body=i["body"], source_url=i["source_url"])
                for i in body["previous_items"]
            ),
        )

    async def _get(self, route: str, path: str, params: dict[str, str]) -> Any:
        req = self._client.build_request(
            "GET",
            self._base + path,
            params=params,
            headers={TOKEN_HEADER: self._token, "Accept": "application/json"},
            timeout=self._http_timeout,
        )
        try:
            # Known edge: a request that first waits more than 3 s for a pool slot can reach this total while it is
            # still connecting, and then counts instead of being an outage. It needs httpx's 100-connection pool to be
            # full, which the few workers of ai-service never fill.
            async with asyncio.timeout(self._timeout):
                return await self._send(route, req)
        except TimeoutError:
            _log_failed(route, TimeoutError(), error_type="timeout")
            raise ContentUnavailable(f"{route}: timeout") from None

    async def _send(self, route: str, req: httpx.Request) -> Any:
        try:
            # Never follow a redirect: it would resend the token to wherever the Location points.
            resp = await self._client.send(req, stream=True, follow_redirects=False)
        except httpx.HTTPError as e:
            _log_failed(route, e, error_type=type(e).__name__)
            raise ContentUnavailable(f"{route}: transport error {type(e).__name__}") from None
        try:
            status = resp.status_code
            if status in (404, 409):
                log.info("content gone", extra={"route": route, "status": status})
                raise ContentChanged(f"{route}: http {status}")
            if status != 200:
                err = ContentUnavailable(f"{route}: http {status}", status=status)
                _log_failed(route, err, status=status)
                raise err
            raw = bytearray()
            async for chunk in resp.aiter_bytes():
                raw.extend(chunk)
                if len(raw) > self._max_body:
                    raise self._bad(route, "too_large")
        except httpx.HTTPError as e:
            _log_failed(route, e, error_type=type(e).__name__)
            raise ContentUnavailable(f"{route}: transport error {type(e).__name__}") from None
        finally:
            await resp.aclose()
        try:
            return json.loads(raw)
        except Exception:  # ValueError, UnicodeDecodeError, RecursionError: never include the body (user text)
            raise self._bad(route, "not_json") from None

    @staticmethod
    def _bad(route: str, problem: str) -> ContentUnavailable:
        """A 200 we cannot use is a server bug: transient for the engine, so the task lands in the DLQ for replay."""
        log.warning("content response invalid", extra={"route": route, "problem": problem})
        return ContentUnavailable(f"{route}: invalid response ({problem})")

"""Retry rules for `ai.tasks` (events/README.md rule 3, CI-A-017; NFR-MQ, D part).

A handler error is one of three kinds:

- **Permanent** (the message can never be applied: not JSON, off-schema, wrong topic; our own result event fails the
  contract): to `ai.tasks.dlq` at once.
- **Infrastructure**: `infrastructure_cause()` returns a cause. Retried without limit and not counted, backoff
  1 s, 5 s, 30 s and then every 30 s (`retry_delays_s`); the message stays uncommitted, so the partition waits and
  the consumer catches up by itself after the outage. One WARN line per minute while it waits.
- **Any other error** counts: 3 retries with `retry_delays_s` (1 s, 5 s, 30 s), then the task fails and the original
  goes to the DLQ with `x-error` and `x-attempts` (= counted runs, 4 with the defaults).

`infrastructure_cause()` is the only place that decides which errors are infrastructure. The list is closed: a
dependency of ai-service (the model provider, the content API, Kafka; Redis once ai-service uses it) could not be
reached: connection refused or reset, DNS failure, a timeout while connecting, server shutting down, HTTP 502/503/504;
from the model provider only (a `ProviderError`) also HTTP 429 and 500, because rate limits and quota are per account,
so any message would fail the same way right now (CI-D-020 (1)). The same statuses from another dependency (the content
API) still count. Everything else counts, so a bad message can never hold a partition for ever. In particular a deadline
that passes after the request was sent counts (CI-D-006 (3)): our own per-call limit (`YT_AI_CALL_TIMEOUT_S`, a bare
`TimeoutError` from `asyncio.wait_for` or `asyncio.timeout`) and an HTTP read or write timeout (the request was sent).
An HTTP pool timeout (waiting for a slot in our own connection pool, nothing sent yet) is not on the list either, so it
counts. The HTTP cases are told apart by the exception type (`httpx.ConnectTimeout` against `httpx.ReadTimeout` and the
others), never by the message. Kafka's own timeouts stay on the list, a deliberate reading of rule 3 that the owner is
asked to confirm: `KafkaTimeoutError` (no partition leader, or the send buffer does not drain) and
`RequestTimedOutError` (an error code from the broker, and also raised by aiokafka itself when its `request_timeout`
passes after a request was sent). The latter is literally "a deadline after the request was sent", but a produce of our
small result events does not depend on the message, so any message would fail the same way. A model answer that fails
validation is not an error of a dependency at all: it takes the repair path and ends as `INVALID_OUTPUT`
(tasks/common.py).
"""

from __future__ import annotations

import socket
from collections.abc import Awaitable, Callable, Sequence

import httpx
from aiokafka import errors as kafka_errors

from .content import ContentUnavailable
from .providers import ProviderError
from .publisher import PublishError

INFRA_HTTP_STATUSES = frozenset({502, 503, 504})
# From the model provider only (CI-D-020 (1)): 429 (throttling, quota) and 500. 400, 401, 403 and 404 keep counting,
# so a wrong key or model name cannot hold a partition for ever.
MODEL_PROVIDER_INFRA_HTTP_STATUSES = frozenset({429, 500})
WARN_EVERY_S = 60.0  # one WARN line per minute while a message waits on infrastructure

# Our own wrappers and the client libraries' wrappers: their cause is looked up in the exception chain. Any other
# exception is judged by its own type only, so a bug raised while handling a timeout does not count as the timeout.
_WRAPPERS: tuple[type[BaseException], ...] = (
    ProviderError,
    ContentUnavailable,
    PublishError,
    httpx.HTTPError,
    kafka_errors.KafkaError,
)
_MAX_CHAIN = 8

# (type, cause) in the order they are tested; subclasses before their bases.
_BY_TYPE: tuple[tuple[type[BaseException], str], ...] = (
    (ConnectionRefusedError, "connection_refused"),
    (ConnectionResetError, "connection_reset"),
    (ConnectionAbortedError, "connection_reset"),
    (BrokenPipeError, "connection_reset"),
    (socket.gaierror, "dns"),
    # Not TimeoutError: our own deadline for a call passes after the request was sent, so it counts (CI-D-006 (3)).
    # Of httpx's timeouts only the connect phase is on the list; ReadTimeout, WriteTimeout and PoolTimeout count.
    (httpx.ConnectTimeout, "connect_timeout"),
    (httpx.RemoteProtocolError, "connection_reset"),  # the server closed the connection without an answer
    (httpx.ReadError, "connection_reset"),
    (httpx.WriteError, "connection_reset"),
    (kafka_errors.KafkaTimeoutError, "timeout"),
    (kafka_errors.RequestTimedOutError, "timeout"),
    (kafka_errors.NoBrokersAvailable, "connection_refused"),
    (kafka_errors.NodeNotReadyError, "connection_refused"),
    (kafka_errors.KafkaUnavailableError, "connection_refused"),
    (kafka_errors.BrokerNotAvailableError, "shutting_down"),  # broker stopping or restarting: leadership moves
    (kafka_errors.LeaderNotAvailableError, "shutting_down"),
    (kafka_errors.NotLeaderForPartitionError, "shutting_down"),
)
# Could not open a connection: the chain usually says why (refused, DNS); if it does not, it is still a refusal.
_CONNECT_FAILED: tuple[type[BaseException], ...] = (httpx.ConnectError, kafka_errors.KafkaConnectionError)


def infrastructure_cause(exc: BaseException) -> str | None:
    """The closed list of rule 3. Returns a fixed cause category when `exc` means a dependency did not answer, None
    for every other error (which then counts). Never returns message text."""
    fallback: str | None = None
    seen: set[int] = set()
    e: BaseException | None = exc
    while e is not None and id(e) not in seen and len(seen) < _MAX_CHAIN:
        seen.add(id(e))
        status = getattr(e, "status", None)
        if type(status) is int and status in INFRA_HTTP_STATUSES:
            return f"http_{status}"
        if type(status) is int and status in MODEL_PROVIDER_INFRA_HTTP_STATUSES and isinstance(e, ProviderError):
            return f"http_{status}"
        for t, cause in _BY_TYPE:
            if isinstance(e, t):
                return cause
        if isinstance(e, _CONNECT_FAILED):
            fallback = "connection_refused"
        if not isinstance(e, _WRAPPERS):
            break
        e = e.__cause__ or e.__context__
    return fallback


def deadline_passed(exc: BaseException) -> bool:
    """True when `exc` means a call's own deadline passed and it is not an outage: a bare `TimeoutError` (our
    per-call limit, `asyncio.wait_for` / `asyncio.timeout`) or an httpx timeout other than `ConnectTimeout`. Read and
    write timeouts pass after the request was sent; a pool timeout passes before anything was sent, waiting for a
    slot in our own connection pool (`nothing_sent` tells it apart). Rule 3 counts all of them (CI-D-006 (3)); the
    synchronous judge answers them as `timeout` (FR-PL-6, E15). Never true for an error on the closed list of
    `infrastructure_cause`; judged by type, never by message."""
    if infrastructure_cause(exc) is not None:
        return False
    seen: set[int] = set()
    e: BaseException | None = exc
    while e is not None and id(e) not in seen and len(seen) < _MAX_CHAIN:
        seen.add(id(e))
        if isinstance(e, httpx.TimeoutException) or type(e) is TimeoutError:
            return True
        if not isinstance(e, _WRAPPERS):
            break
        e = e.__cause__ or e.__context__
    return False


def nothing_sent(exc: BaseException) -> bool:
    """True when the chain holds an `httpx.PoolTimeout`: no request left the process, so nothing can be billed."""
    seen: set[int] = set()
    e: BaseException | None = exc
    while e is not None and id(e) not in seen and len(seen) < _MAX_CHAIN:
        seen.add(id(e))
        if isinstance(e, httpx.PoolTimeout):
            return True
        if not isinstance(e, _WRAPPERS):
            break
        e = e.__cause__ or e.__context__
    return False


Sleep = Callable[[float], Awaitable[None]]
Warn = Callable[[str, str], None]  # (dependency, cause)


class Retry:
    """Retry state of one message. Every step of the message (content read, model call, handler run, publish)
    shares it, so "3 counted retries" is per message, not per step."""

    def __init__(self, delays: Sequence[float], sleep: Sleep, warn: Warn | None = None) -> None:
        if not delays:
            raise ValueError("retry needs at least one delay")
        self._delays = tuple(delays)
        self._sleep = sleep
        self._warn = warn
        self.counted = 0  # errors that counted so far
        self.waits = 0  # infrastructure waits so far (not counted; for logs and tests)
        self._outage = 0  # infrastructure waits since the last success or counted error: picks the backoff step

    @property
    def attempts(self) -> int:
        """Runs that counted, including the first: the `x-attempts` header of a dead letter."""
        return self.counted + 1

    @property
    def exhausted(self) -> bool:
        return self.counted >= len(self._delays)

    def succeeded(self) -> None:
        self._outage = 0

    async def wait_counted(self) -> bool:
        """Sleep before the next try of an error that counts, whatever it is. False when the retries are used up."""
        self._outage = 0
        if self.exhausted:
            return False
        delay = self._delays[self.counted]
        self.counted += 1
        await self._sleep(delay)
        return True

    async def wait(self, exc: BaseException, dependency: str) -> bool:
        """Sleep before the next try of a step that raised `exc`. False when the counted retries are used up: the
        caller then fails the message. Infrastructure errors always return True (after the backoff)."""
        cause = infrastructure_cause(exc)
        if cause is not None:
            delay = self._delays[min(self._outage, len(self._delays) - 1)]
            self._outage += 1
            self.waits += 1
            if self._warn is not None:
                self._warn(dependency, cause)
            await self._sleep(delay)
            return True
        return await self.wait_counted()

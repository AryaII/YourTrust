"""Task engine for `ai.tasks` -> `ai.results` (FR-BT-5, FR-PL-3; docs/phase1-a3-brief.md "Engine").

- Dispatch by `event_type` to a Handler; a type without a handler gets `ai.task_failed` `UNSUPPORTED_TASK`.
- A message that is not a valid task goes to `<topic>.dlq` at once: no retry, no model call, offset committed.
- At-least-once: an offset is committed only after its result (or failure event) was acknowledged by the broker, and
  per partition only up to the highest offset below which everything is done (the watermark; Kafka commits
  "next offset to read", so offset + 1).
- Bounded pool: at most `workers` tasks in flight; the loop does not fetch while the pool is full.
- Retry and DLQ follow events/README.md rule 3 (CI-A-017), see `yt_ai/retry.py`: an outage of a dependency (model
  provider, content API, Kafka) is retried in place without limit and not counted, the partition waits (nothing past
  it is committed); any other error of a step (model call, content read, handler run, publish) counts, 3 retries per
  message with `retry_delays_s`, then `ai.task_failed` plus the original message on the DLQ with `x-error` and
  `x-attempts` (replayable with `make dlq-replay`). A model vendor that refuses the input itself (`ProviderRefused`,
  content inspection) ends the task at once as `INPUT_REFUSED`: the same text is refused again, so no retry, no DLQ.
- Idempotency: a result's `event_id` is UUIDv5("<event_type>:<task_id>"), so a duplicate or replay produces the same
  id and the Go side dedupes on `processed_events`. A bounded in-process record of finished tasks makes a duplicate
  delivery (also after the engine restarts its consumer) cost no model call and publish nothing again: the outcome
  was acknowledged by the broker before it was recorded. The record is lost when the process restarts; then the
  model is called once more and the same event_id is published again.
- Every outgoing event is validated against the contract first; an invalid one is our bug: `INTERNAL`, DLQ.
AI output is advice, never an action (AGENTS.md §8): the only thing this module does with a result is publish it.
"""

from __future__ import annotations

import asyncio
import json
import logging
import uuid
from collections import OrderedDict
from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass, replace
from datetime import UTC, datetime
from typing import Any, Protocol

from .budget import BudgetGuard
from .config import Settings
from .consumer import (
    DLQ_SUFFIX,
    GROUP,
    TOPIC,
    Consumer,
    ConsumerFactory,
    Message,
    default_consumer_factory,
    parse,
)
from .content import ContentChanged, ContentSource, ContentUnavailable
from .errors import (
    TaskFailed,
    input_changed,
    input_refused,
    input_unavailable,
    internal,
    model_unavailable,
    unsupported_task,
)
from .events import EventValidator
from .ns import NS
from .providers import CompletionRequest, CompletionResult, Provider, ProviderError, ProviderRefused
from .publisher import OutMessage, Publisher, PublishError
from .retry import WARN_EVERY_S, Retry, infrastructure_cause

log = logging.getLogger(__name__)

# Fixed forever: changing it changes every event_id and breaks deduplication of replays on the Go side.
EVENT_ID_NAMESPACE = uuid.UUID("5b0f7c8e-2a41-5d36-9e7a-41a3c6d2b9f0")
RESULTS_TOPIC = "ai.results"
PRODUCER = "ai-service"
DONE_CACHE_SIZE = 10_000  # task ids with a final outcome, kept for duplicate deliveries
TASK_NAMES: Mapping[str, str] = {
    "ai.precheck_requested": "precheck",
    "ai.summary_requested": "summary",
    "ai.verify_requested": "verify",
    "ai.screen_requested": "screen",
}

Clock = Callable[[], datetime]
Sleep = Callable[[float], Awaitable[None]]


def utc_now() -> datetime:
    return datetime.now(UTC)


def rfc3339(t: datetime) -> str:
    return t.astimezone(UTC).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def event_id(event_type: str, task_id: str) -> str:
    return str(uuid.uuid5(EVENT_ID_NAMESPACE, f"{event_type}:{task_id}"))


@dataclass(frozen=True)
class Task:
    event_type: str  # ai.precheck_requested | ...
    name: str  # precheck | summary | verify | screen (the `task` field of ai.task_failed)
    task_id: str
    aggregate_id: str
    payload: Mapping[str, Any]
    request_id: str | None

    @classmethod
    def from_event(cls, ev: Mapping[str, Any]) -> Task:
        et = str(ev["event_type"])
        return cls(
            et,
            TASK_NAMES[et],
            str(ev["payload"]["task_id"]),
            str(ev["aggregate_id"]),
            ev["payload"],
            ev.get("request_id"),
        )


@dataclass(frozen=True)
class Result:
    """What a handler returns; the engine wraps it in the envelope, validates and publishes it."""

    event_type: str  # e.g. ai.precheck_completed
    aggregate_type: str
    aggregate_id: str
    payload: dict[str, Any]


class Handler(Protocol):
    async def __call__(self, task: Task, ctx: TaskContext) -> Result: ...


class TaskContext:
    """Everything a handler may use. Model calls and content reads go through here so timeout, retry and the
    budget always apply. Counters cover every call of the task, including repair calls."""

    def __init__(
        self,
        task: Task,
        settings: Settings,
        provider: Provider,
        content: ContentSource,
        budget: BudgetGuard,
        clock: Clock,
        sleep: Sleep,
        call_grace_s: float,
        retry: Retry | None = None,
    ) -> None:
        self.task = task
        self.retry = retry or Retry(settings.retry_delays_s, sleep)
        self.settings = settings
        self.content = content
        self._provider, self._budget, self._clock, self._sleep = provider, budget, clock, sleep
        self._grace = call_grace_s
        self.attempts = 0  # model calls started, including retries
        self.calls = 0  # model calls that returned
        self.tokens_in = self.tokens_out = 0
        self.model = ""
        self._first: datetime | None = None
        self._last: datetime | None = None

    def clock(self) -> datetime:
        """The injected clock (tests never really wait)."""
        return self._clock()

    @property
    def latency_ms(self) -> int:
        """From the start of the first model call to the end of the last one (injected clock)."""
        if self._first is None or self._last is None:
            return 0
        return max(0, int((self._last - self._first).total_seconds() * 1000))

    def _log(self, msg: str, level: int = logging.INFO, **extra: Any) -> None:
        log.log(level, msg, extra={"task_id": self.task.task_id, "task": self.task.name, **extra})

    def _failed(self, what: str, e: BaseException) -> None:
        """Per-try log line. An outage is DEBUG here: the engine logs one WARN per minute while a message waits."""
        cause = infrastructure_cause(e)
        level = logging.DEBUG if cause else logging.WARNING
        self._log(what, level, attempt=self.attempts, error_type=type(e).__name__, cause=cause)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        """One model call with budget check, timeout and retries (`yt_ai/retry.py`): an outage is retried without
        limit; any other provider error counts. Raises TaskFailed when the counted retries are used up."""
        req = replace(req, timeout_s=self.settings.call_timeout_s)
        while True:
            self._budget.check(self.task.name)  # raises BUDGET_EXHAUSTED: no call is made
            self.attempts += 1
            started = self._clock()
            if self._first is None:
                self._first = started
            try:
                res = await asyncio.wait_for(self._provider.complete(req), timeout=req.timeout_s + self._grace)
            except ProviderRefused as e:  # the vendor refused the text: a retry gets the same answer
                self._last = self._clock()
                self._log("model refused the input", logging.WARNING, attempt=self.attempts, error_code=e.code)
                raise input_refused() from None
            except (ProviderError, TimeoutError) as e:
                self._last = self._clock()
                self._failed("model call failed", e)
                if await self.retry.wait(e, "model"):
                    continue
                raise model_unavailable() from None
            self.retry.succeeded()
            self._last = self._clock()
            self._budget.add(self.task.name, res.tokens_in + res.tokens_out)
            self.calls += 1
            self.tokens_in += res.tokens_in
            self.tokens_out += res.tokens_out
            self.model = res.model
            self._log(
                "model call",
                attempt=self.attempts,
                model=res.model,
                tokens_in=res.tokens_in,
                tokens_out=res.tokens_out,
                latency_ms=int((self._last - started).total_seconds() * 1000),
            )
            return res

    async def read[T](self, fn: Callable[[], Awaitable[T]]) -> T:
        """One content-source read with timeout and retries. Outage -> retried without limit; any other error of the
        source counts, then INPUT_UNAVAILABLE (retryable, DLQ); changed content -> INPUT_UNAVAILABLE at once (not
        retryable)."""
        while True:
            try:
                value = await asyncio.wait_for(fn(), timeout=self.settings.call_timeout_s + self._grace)
            except ContentChanged:
                raise input_changed() from None
            except (ContentUnavailable, TimeoutError) as e:
                self._failed("content read failed", e)
                if await self.retry.wait(e, "content"):
                    continue
                raise input_unavailable() from None
            self.retry.succeeded()
            return value


class _Part:
    """Offsets of one partition: fetched (pending) and the next offset to commit."""

    __slots__ = ("committed", "next", "pending")

    def __init__(self) -> None:
        self.pending: dict[int, bool] = {}  # offset -> done
        self.next: int | None = None  # every offset below this is done
        self.committed: int | None = None


class Watermark:
    """Per-partition commit watermark. A partition revoked in a rebalance is forgotten; a late `done` for it only
    touches the orphaned `_Part`, so it cannot mark a re-fetched offset of a new assignment as done."""

    def __init__(self) -> None:
        self._parts: dict[Any, _Part] = {}

    def add(self, tp: Any, offset: int) -> _Part:
        part = self._parts.setdefault(tp, _Part())
        part.pending[offset] = False
        return part

    @staticmethod
    def done(part: _Part, offset: int) -> None:
        if offset not in part.pending:
            return
        part.pending[offset] = True
        for off in sorted(part.pending):
            if not part.pending[off]:
                break
            del part.pending[off]
            part.next = off + 1

    def committable(self, tps: set[Any] | None = None) -> dict[Any, int]:
        return {
            tp: p.next
            for tp, p in self._parts.items()
            if p.next is not None and p.next != p.committed and (tps is None or tp in tps)
        }

    def committed(self, offsets: Mapping[Any, int]) -> None:
        for tp, off in offsets.items():
            if tp in self._parts:
                self._parts[tp].committed = off

    def forget(self, tps: set[Any]) -> None:
        for tp in tps:
            self._parts.pop(tp, None)


class TaskEngine:
    def __init__(
        self,
        settings: Settings,
        validator: EventValidator,
        provider: Provider,
        content: ContentSource,
        publisher: Publisher,
        handlers: Mapping[str, Handler],
        consumer_factory: ConsumerFactory = default_consumer_factory,
        clock: Clock = utc_now,
        sleep: Sleep = asyncio.sleep,
        call_grace_s: float = 2.0,  # wait_for(timeout_s + grace): the provider's own timeout should fire first
        drain_timeout_s: float = 8.0,  # below the app's 10 s shutdown wait
        poll_timeout_ms: int = 500,
    ) -> None:
        unknown = set(handlers) - set(TASK_NAMES)
        if unknown:
            raise ValueError(f"handlers for unknown task types: {sorted(unknown)}")
        budgets = {
            "precheck": settings.daily_budget_precheck,
            "summary": settings.daily_budget_summary,
            "verify": settings.daily_budget_verify,
        }
        unbudgeted = {TASK_NAMES[et] for et in handlers} - set(budgets)
        if unbudgeted:  # a missing budget would read as 0 and fail every task with BUDGET_EXHAUSTED
            raise ValueError(f"no daily budget configured for task types: {sorted(unbudgeted)}")
        self._s = settings
        self._validator = validator
        self._provider = provider
        self._content = content
        self._publisher = publisher
        self._handlers = dict(handlers)
        self._factory = consumer_factory
        self._clock, self._sleep = clock, sleep
        self._grace, self._drain_s, self._poll_ms = call_grace_s, drain_timeout_s, poll_timeout_ms
        ns = NS(settings.ns)
        self.source_topic = ns.topic(TOPIC)
        self.dlq_topic = ns.topic(TOPIC + DLQ_SUFFIX)
        self.results_topic = ns.topic(RESULTS_TOPIC)
        self.budget = BudgetGuard(budgets, clock)
        self._wm = Watermark()
        self._group = NS(settings.ns).group(GROUP)
        self._done: OrderedDict[str, None] = OrderedDict()  # task ids whose final outcome the broker acknowledged
        self._busy: dict[str, asyncio.Future[bool]] = {}  # True: the run published its outcome
        self._warned: dict[tuple[str, int, str], datetime] = {}
        self._commit_warned: datetime | None = None
        self._inflight: set[asyncio.Task[None]] = set()
        self._consumer: Consumer | None = None
        self.fatal: str | None = None
        self.running = False
        self.counts: dict[str, int] = {"completed": 0, "failed": 0, "invalid": 0, "duplicate": 0}

    # ── supervision ──────────────────────────────────────────────────────────────────────────────────────────────
    async def supervise(self, stop: asyncio.Event, backoff_s: tuple[float, ...] = (1.0, 5.0, 30.0)) -> None:
        """Run the engine until `stop`; after a fatal stop (broker did not ack, start failed, engine bug) start it
        again with a fresh consumer after a backoff. Offsets past the failure were never committed, so the restarted
        consumer re-reads them. `/readyz` is 503 while the engine is down."""
        failures = 0
        while not stop.is_set():
            try:
                await self.run(stop)
            except asyncio.CancelledError:
                raise
            except Exception as e:
                self._stop_fatal("engine run failed", e)
            if stop.is_set():
                return
            if self.fatal is None:  # run() returned without a fatal error and without stop: start again at once
                failures = 0
                continue
            delay = backoff_s[min(failures, len(backoff_s) - 1)]
            failures += 1
            log.warning("task engine restarting", extra={"reason": self.fatal, "delay_s": delay, "restarts": failures})
            try:
                await asyncio.wait_for(stop.wait(), timeout=delay)
            except TimeoutError:
                pass

    # ── main loop ────────────────────────────────────────────────────────────────────────────────────────────────
    async def run(self, stop: asyncio.Event) -> None:
        self.fatal = None
        self._wm = Watermark()  # a new consumer gets a new assignment; offsets come from the committed position
        consumer = self._factory(self._s, self._on_revoked)
        self._consumer = consumer
        consumer_started = False
        try:
            await self._publisher.start()
            await consumer.start()
            consumer_started = True
            self.running = True
            log.info("task engine started", extra={"topic": self.source_topic, "workers": self._s.workers})
            while not stop.is_set() and self.fatal is None:
                free = self._s.workers - len(self._inflight)
                if free <= 0:  # pool full: do not fetch, wait for a slot
                    await asyncio.wait(
                        set(self._inflight), timeout=self._poll_ms / 1000, return_when=asyncio.FIRST_COMPLETED
                    )
                else:
                    batches = await consumer.getmany(timeout_ms=self._poll_ms, max_records=free)
                    for tp, msgs in batches.items():
                        for m in msgs:
                            part = self._wm.add(tp, m.offset)
                            t = asyncio.create_task(self._guarded(part, m))
                            self._inflight.add(t)
                            t.add_done_callback(self._inflight.discard)
                await self._commit()
        finally:
            self.running = False
            await self._drain()
            if consumer_started:
                await self._commit()
                await consumer.stop()
            await self._publisher.stop()
            self._consumer = None
            log.info("task engine stopped", extra={"fatal": self.fatal, **self.counts})

    async def _drain(self) -> None:
        if not self._inflight:
            return
        _, pending = await asyncio.wait(set(self._inflight), timeout=self._drain_s)
        for t in pending:  # not done: not committed, so the broker delivers them again after a restart
            t.cancel()
        if pending:
            await asyncio.gather(*pending, return_exceptions=True)
            log.warning("in-flight tasks cancelled at shutdown", extra={"count": len(pending)})

    async def _commit(self, tps: set[Any] | None = None) -> None:
        offsets = self._wm.committable(tps)
        if not offsets or self._consumer is None:
            return
        try:
            await self._consumer.commit(offsets)
        except asyncio.CancelledError:
            raise
        except Exception as e:  # e.g. CommitFailedError during a rebalance: retried on the next loop
            now = self._clock()
            if self._commit_warned is None or (now - self._commit_warned).total_seconds() >= WARN_EVERY_S:
                self._commit_warned = now  # one WARN per minute, as while waiting on an outage (rule 3)
                log.warning("offset commit failed", extra={"error_type": type(e).__name__})
            return
        self._wm.committed(offsets)

    async def _on_revoked(self, tps: set[Any]) -> None:
        await self._commit(tps)
        self._wm.forget(tps)

    async def _guarded(self, part: _Part, m: Message) -> None:
        try:
            await self._process(m)
        except asyncio.CancelledError:
            raise
        except PublishError as e:  # not even the dead letter was acknowledged: stop, do not commit past it
            self._stop_fatal("publish failed", e)
            return
        except Exception as e:  # an engine bug: stop rather than commit past an unprocessed message
            self._stop_fatal("engine error", e)
            return
        Watermark.done(part, m.offset)

    def _stop_fatal(self, what: str, e: Exception) -> None:
        if self.fatal is None:
            self.fatal = f"{what}: {type(e).__name__}"
        log.error("task engine stopping", extra={"reason": what, "error_type": type(e).__name__})

    # ── one message ──────────────────────────────────────────────────────────────────────────────────────────────
    async def _process(self, m: Message) -> None:
        retry = Retry(self._s.retry_delays_s, self._sleep, lambda dep, cause: self._warn_infra(m, dep, cause))
        event, reason = parse(m.value, self._validator)
        if event is None:  # permanent: to the DLQ at once
            self.counts["invalid"] += 1
            log.warning("invalid task message", extra={"reason": reason, "partition": m.partition, "offset": m.offset})
            await self._publish_or_dead_letter([self._dead_letter(m, reason, retry.attempts)], m, retry)
            return
        task = Task.from_event(event)
        while (busy := self._busy.get(task.task_id)) is not None:  # same task already running (duplicate delivery)
            if await asyncio.shield(busy):  # its outcome is published: no second model call, no second message
                self.counts["duplicate"] += 1
                log.info("duplicate task, outcome already published", extra={"task_id": task.task_id})
                return
        if task.task_id in self._done:
            self._done.move_to_end(task.task_id)
            self.counts["duplicate"] += 1
            log.info("duplicate task, result already published", extra={"task_id": task.task_id, "task": task.name})
            return
        fut: asyncio.Future[bool] = asyncio.get_running_loop().create_future()
        self._busy[task.task_id] = fut
        published = False
        try:
            outs, final = await self._execute(task, m, retry)
            if await self._publish_or_dead_letter(outs, m, retry) and final:
                self._remember(task.task_id)  # only after the broker acknowledged it (record after publish)
            published = True
        finally:
            del self._busy[task.task_id]
            fut.set_result(published)  # False when publishing failed: a waiting duplicate then runs the task itself

    async def _publish(self, outs: list[OutMessage], retry: Retry) -> bool:
        """Send each message and wait for the broker's ack. A Kafka outage is retried without limit; any other
        publish error counts. False when the counted retries are used up."""
        for out in outs:
            while True:
                try:
                    await self._publisher.send(out)
                except PublishError as e:
                    cause = infrastructure_cause(e)
                    log.log(
                        logging.DEBUG if cause else logging.WARNING,
                        "publish failed",
                        extra={"topic": out.topic, "error_type": type(e.__cause__ or e).__name__, "cause": cause},
                    )
                    if await retry.wait(e, "kafka"):
                        continue
                    return False
                retry.succeeded()
                break
        return True

    async def _publish_or_dead_letter(self, outs: list[OutMessage], m: Message, retry: Retry) -> bool:
        """Publish `outs`; True when they were all acknowledged. When a publish error that counts used up the
        retries, dead-letter the original instead (one more try) and return False; when even that fails, raise
        PublishError: the engine stops without committing past the message."""
        if await self._publish(outs, retry):
            return True
        dead = self._dead_letter(m, "publish_failed", retry.attempts)
        log.error("results not acknowledged, dead-lettering", extra={"partition": m.partition, "offset": m.offset})
        if not await self._publish([dead], retry):
            raise PublishError("dead letter not acknowledged")
        return False

    def _warn_infra(self, m: Message, dependency: str, cause: str) -> None:
        """One WARN line per minute per (topic, partition, dependency) while messages wait on an outage."""
        key = (m.topic, m.partition, dependency)
        now = self._clock()
        last = self._warned.get(key)
        if last is not None and (now - last).total_seconds() < WARN_EVERY_S:
            return
        self._warned[key] = now
        log.warning(
            "waiting on infrastructure",
            extra={
                "group": self._group,
                "topic": m.topic,
                "partition": m.partition,
                "dependency": dependency,
                "cause": cause,
            },
        )

    def _remember(self, task_id: str) -> None:
        self._done[task_id] = None
        while len(self._done) > DONE_CACHE_SIZE:
            self._done.popitem(last=False)

    async def _execute(self, task: Task, m: Message, retry: Retry) -> tuple[list[OutMessage], bool]:
        """Run the handler and build the messages to publish. Returns (messages, final)."""
        ctx = TaskContext(
            task, self._s, self._provider, self._content, self.budget, self._clock, self._sleep, self._grace, retry
        )
        handler = self._handlers.get(task.event_type)
        failure: TaskFailed
        if handler is None:
            failure = unsupported_task()
        else:
            outcome = await self._run_handler(handler, task, ctx)
            if isinstance(outcome, TaskFailed):
                failure = outcome
            else:
                result = outcome
                event = self._envelope(
                    result.event_type, result.aggregate_type, result.aggregate_id, result.payload, task
                )
                if not self._validator.errors(event):
                    self.counts["completed"] += 1
                    log.info(
                        "task completed",
                        extra={
                            "task_id": task.task_id,
                            "task": task.name,
                            "event_type": result.event_type,
                            "model": ctx.model,
                            "calls": ctx.calls,
                            "tokens_in": ctx.tokens_in,
                            "tokens_out": ctx.tokens_out,
                            "latency_ms": ctx.latency_ms,
                        },
                    )
                    return [self._message(event)], True
                log.error(
                    "own result event failed validation",
                    extra={"task_id": task.task_id, "event_type": result.event_type},
                )
                failure = internal("own_event_invalid")

        self.counts["failed"] += 1
        outs: list[OutMessage] = []
        failed = self._envelope(
            "ai.task_failed",
            "ai_task",
            task.task_id,
            {
                "task_id": task.task_id,
                "task": task.name,
                "error_code": failure.code.value,
                "retryable": failure.retryable,
            },
            task,
        )
        if self._validator.errors(failed):  # cannot happen with a valid task; never publish an invalid event
            log.error("own failure event failed validation", extra={"task_id": task.task_id})
            failure = internal("own_event_invalid")
        else:
            outs.append(self._message(failed))
        if failure.dlq:
            outs.append(self._dead_letter(m, failure.reason, ctx.retry.attempts))
        log.warning(
            "task failed",
            extra={
                "task_id": task.task_id,
                "task": task.name,
                "error_code": failure.code.value,
                "retryable": failure.retryable,
                "dlq": failure.dlq,
                "attempts": ctx.retry.attempts,
            },
        )
        return outs, not failure.retryable and not failure.dlq

    async def _run_handler(self, handler: Handler, task: Task, ctx: TaskContext) -> Result | TaskFailed:
        """The handler's own retries (model, content) happen inside it, through `ctx`, where outages are waited out. An
        exception that escapes the handler is therefore our bug, whatever its type: it always counts (3 retries, then
        INTERNAL + DLQ), so it can never hold the partition (review of NFR-MQ)."""
        while True:
            try:
                return await handler(task, ctx)
            except TaskFailed as f:
                return f
            except asyncio.CancelledError:
                raise
            except Exception as e:  # the message text may quote task content, so log the type only
                log.error("handler error", extra={"task_id": task.task_id, "error_type": type(e).__name__})
                if not await ctx.retry.wait_counted():
                    return internal("handler_error")

    # ── message building ─────────────────────────────────────────────────────────────────────────────────────────
    def _envelope(
        self, event_type: str, aggregate_type: str, aggregate_id: str, payload: Mapping[str, Any], task: Task
    ) -> dict[str, Any]:
        return {
            "event_id": event_id(event_type, task.task_id),
            "event_type": event_type,
            "event_version": 1,
            "occurred_at": rfc3339(self._clock()),
            "aggregate_type": aggregate_type,
            "aggregate_id": aggregate_id,
            "request_id": task.request_id,
            "producer": PRODUCER,
            "payload": dict(payload),
        }

    def _message(self, event: Mapping[str, Any]) -> OutMessage:
        headers: list[tuple[str, bytes]] = []
        if event.get("request_id"):
            headers.append(("x-request-id", str(event["request_id"]).encode()))
        headers += [
            ("event-type", str(event["event_type"]).encode()),
            ("event-version", str(event["event_version"]).encode()),
        ]
        value = json.dumps(event, ensure_ascii=False, separators=(",", ":")).encode()
        return OutMessage(self.results_topic, str(event["aggregate_id"]).encode(), value, tuple(headers))

    def _dead_letter(self, m: Message, reason: str, attempts: int) -> OutMessage:
        """Original key and value byte for byte (infra/kafka/dlq-replay.sh copies key and value back to the source
        topic); our headers describe why. Earlier x-* diagnosis headers are replaced, other headers are kept."""
        ours = {"x-error", "x-attempts", "x-original-topic", "x-original-partition", "x-original-offset"}
        kept = tuple((k, v) for k, v in (m.headers or ()) if k not in ours)
        added = (
            ("x-error", reason.encode()),
            ("x-attempts", str(attempts).encode()),
            ("x-original-topic", m.topic.encode()),
            ("x-original-partition", str(m.partition).encode()),
            ("x-original-offset", str(m.offset).encode()),
        )
        return OutMessage(self.dlq_topic, m.key, m.value, kept + added)

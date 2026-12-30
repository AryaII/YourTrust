# internal/platform/kafka: outbox relay, consumer loop, kafka-go adapters

Written by agent D (a3) on 2026-12-22, when the owner pulled the relay and `ai-task-dispatcher` forward from M5. The
open questions are in `docs/contract-issues.md` CI-D-002. `kafka.go` (the `Ping` readiness check) belongs to A and
is unchanged.

| File | What |
|---|---|
| `message.go` | `Message`, `Record`, the `Producer` and `Fetcher` interfaces, `Permanent`, `RetryDelays` (1 s, 5 s, 30 s), `Sleep` |
| `client.go` | `Writer` (kafka-go, acks=all, murmur2 = the same partition as aiokafka, no auto-create) and `Reader` (group reader, manual commit, new group starts at the earliest offset) |
| `relay.go` | `Relay`: `outbox_events` → Kafka |
| `consumer.go` | `Consumer`: fetch → handler → commit; wait out infrastructure errors without counting them; retry other errors 3 times, then dead-letter them; dead-letter what can never be applied at once |
| `infra.go` | `Infrastructure(err)`: the closed list of rule 3 (CI-A-017, CI-D-006 (3)), added by agent A (a1) |
| `dlq.go` | `DeadLetter` (the `<topic>.dlq` message), `ReplayMessage` and `Replayer` (`make dlq-replay`), added by agent A (a1) for NFR-MQ |

Jobs that use it (`cmd/worker`, registered from `init`): `outbox-relay` (`relay_job.go`) and `ai-task-dispatcher`
(`ai_dispatch_job.go`: `bounty.submitted` → one `ai.precheck_requested`; `bounty.published` with `mode=ai` → one
`ai.verify_requested`, attempt 1); `ai-result-handler` (`ai_result_job.go`, agent A) routes verify results to
`ai_result_verify.go` (agent D), and will write the next verify attempt after B7 through `ai_verify_task.go` (agent
D) once a1's `NextVerifyAttempt` is on main (not wired yet).

## Guarantees

- **Relay.** One pass = one transaction: `pg_try_advisory_xact_lock` (one active relay; a second worker is a hot
  standby, so two relays never send one key out of order), claim the oldest pending rows `FOR UPDATE`, produce,
  mark the acknowledged rows `sent` and count `attempts` on the others, commit. A batch stays under 100 rows and
  900 KiB, so kafka-go sends one produce request per partition: one key's rows succeed or fail together.
  Kafka down → rows stay `pending` and are sent once Kafka is back (nothing lost). Crash after the broker's ack and
  before the commit → the row is sent again, byte for byte (same `event_id`); consumers dedupe on `event_id`.
- **Consumer.** One message at a time; the offset is committed only after the handler's transaction committed.
- **Lag (CI-O-010).** `Reader.Fetch` copies the partition's high watermark into `Record.HighWaterMark`; `Consumer`
  sets `kafka_consumer_lag{group,topic}` (`platform/metrics`) to the sum over the partitions of that group and topic in this process (a process-wide table, so a Consumer built per batch still adds up) of the
  messages not yet committed: at fetch time the message itself counts, after its commit it does not. `group` is the
  plain name of `events/topics.yaml`, `topic` the full (namespaced) name. The value is as of the last fetch or commit:
  a consumer stuck on one message keeps showing that message's lag, an idle one its last value (0 once caught up).
  A Record without a high watermark (fakes) changes nothing. A partition revoked by a rebalance keeps its last value until it is fetched again (one worker replica today). The telemetry writer's batch fast path (`internal/telemetry`, agent D) does not go through `Consumer` and sets no lag yet.
  A handler error is one of three kinds (`events/README.md` rule 3): an **infrastructure** error (`Infrastructure`,
  below) is retried without limit and not counted, after 1 s, 5 s, 30 s and then every 30 s, with one WARN line
  `kafka consumer waiting on infrastructure` per minute (group, topic, partition, offset, `dependency`) and one INFO
  line `kafka dependency reachable again` when it succeeds; a **`Permanent`** error is dead-lettered at once; **any
  other** error counts and is retried after 1 s, 5 s and 30 s. Infrastructure errors in between neither count nor
  reset the count, so a bad message cannot hold its partition for ever. Nothing is committed while a message is
  retried (nothing lost; the partition waits). With `DLQ` set (every worker consumer: `DLQ: d.DLQ`, NFR-MQ) a
  message whose counted error is still there after the third retry, and a `Permanent(err)` one at once, goes to
  `<topic>.dlq` with the same key, value and headers plus `x-error`, `x-attempts` (the counted runs),
  `x-group`, `x-original-topic`, `x-original-partition`, `x-original-offset` (the header names
  ai-service uses too). Its offset is committed only after the dead-letter topic acknowledged it; a failed
  dead-letter publish is retried every 30 s without a commit. It is logged at ERROR with its position, never its
  value, and counted in `yt_kafka_dead_letters_total{group,topic}` (`platform/metrics`; `topic` is the source
  topic as consumed, the same label value as `kafka_consumer_lag`), one per acknowledged dead-letter publish: a
  refused publish is not counted, while a failed commit after it can bring the message back and count it again,
  matching the second copy in `.dlq`. Without `DLQ` (tests, tools) the consumer keeps the pre-M5 behaviour: retry
  every 30 s, log and skip
  `Permanent`. A shutdown never commits a message it did not finish.
- **Dead letters and replay.** `make dlq-replay TOPIC=<topic>.dlq` runs `worker dlq-replay` (`cmd/worker/dlq_job.go`):
  group `dlq-replay.<topic>` reads the dead-letter topic, and each message goes back to `<topic>` with its key, value
  and original headers (the dead-letter headers removed, `x-replayed-from` added); its dead-letter offset is
  committed after the source topic acknowledged it. One run copies only what the dead-letter topic held when it
  started (end offsets read first), so a message that fails again at once waits for the next run instead of looping;
  it stops at those offsets or after 15 s without a message. Every group of the source topic sees the replayed
  message, and those that had applied it skip it (`processed_events` or version-checked writes). Topic names are
  plain or with the worker's own `YT_NS` prefix (the compose worker has none). Like every worker command it opens
  PostgreSQL first, so PostgreSQL must be up.
- **After an outage.** Nothing is dead-lettered because PostgreSQL, Redis, Kafka, Elasticsearch or MinIO cannot be
  reached, however long the outage: each consumer waits on the message it holds and catches up by itself when the
  dependency is back (CI-A-017). The message in flight when the outage starts may get `unexpected EOF` or a read
  timeout, which counts once (of 3); an Elasticsearch 503 answer counts today (see below). `make dlq-replay` is needed only after the cause of a dead letter is fixed: a handler bug, or a
  dependency that accepted connections and then hung (a deadline after the request was sent counts, CI-D-006 (3)).
- **Infrastructure errors** (`Infrastructure(err) (dependency, ok)`, `infra.go`). The test is: would every message
  fail the same way right now? The list is closed, checked by type or code through every `%w` wrapping, never by
  message text:

  | Client | On the list (not counted) | Not on the list (counts) |
  |---|---|---|
  | pgx v5 | `*pgconn.ConnectError` (refused, DNS, a timeout while connecting, a refused login, the server starting); `*pgconn.PgError` of class `08`, `57P01` admin_shutdown, `57P02` crash_shutdown, `57P03` cannot_connect_now | `57014` query_canceled (`statement_timeout`), `context.DeadlineExceeded` while the query runs, every other SQLSTATE |
  | go-redis v9 | `redis.ErrClosed` (client shut down); a `LOADING` reply (Redis error code, read with `redis.HasErrorPrefix`) | the pool timeout (waiting for a free connection of our own pool), every other reply |
  | kafka-go (not franz-go: the repository uses `segmentio/kafka-go`) | `LeaderNotAvailable`, `NotLeaderForPartition`, `BrokerNotAvailable`, `NetworkException`, `GroupCoordinatorNotAvailable` | `RequestTimedOut` and every other code |
  | net (every client: Elasticsearch, MinIO, HTTP) | `*net.DNSError`; `*net.OpError` with `Op == "dial"` (refused, unreachable, a timeout while connecting); `ECONNREFUSED`, `ECONNRESET`, `ECONNABORTED`, `EPIPE` | a read or write that times out (`*net.OpError` with another `Op`), `io.EOF` |
  | HTTP | an error implementing `HTTPStatusError` (`HTTPStatus() int`) with 502, 503 or 504 | every other status |
  | context | — (the consumer's own shutdown is its `ctx` ending, handled before the check: no commit, no count) | `context.DeadlineExceeded`, `context.Canceled` from the handler's own context |

  A `Permanent` error is never infrastructure. The price of counting a deadline after the request was sent: a
  dependency that accepts connections and then hangs dead-letters messages after 3 retries, repaired with
  `make dlq-replay`. `claim.ESError` (agent B's) has no `HTTPStatus()` method yet, so an Elasticsearch 503 answer
  counts today; Elasticsearch being unreachable is a net error and is on the list.

  Limits of the list: (1) it is for clients of the consumer's own dependencies; a handler that dials a host taken
  from the message must not pass that DNS or dial error through as is. (2) `EPIPE` and `ECONNABORTED` are treated as
  "reset"; a reset counts as infrastructure even after the request was sent, so a dependency that resets the
  connection for one particular message would hold its partition (no consumer has such a dependency today; asked
  in the PR). (3) An HTTP adapter must give its dialer a timeout shorter than `http.Client.Timeout`; otherwise a
  timeout while connecting comes back as the client's deadline, not as a dial error, and counts. (4)
  `kafka-go`'s `WriteErrors` does not unwrap, so a handler that produced through a `Writer` would have a broker
  outage counted; every handler writes the outbox instead.
- **Order after a dead letter.** A dead-lettered message no longer blocks its partition, so later messages of its
  key can be applied before it is replayed. Handlers read state from PostgreSQL, never from event order (rule 4).
- **Dispatcher.** `processed_events (ai-task-dispatcher, event_id)` and the task's outbox row are written in one
  transaction, so a redelivered source event writes nothing. A pre-check task is recorded on its submission in that
  same transaction through `bounty.RecordPrecheckTask` (CI-A-013 (1)), so the `ai.task_failed` of the task, which
  carries only the `task_id`, reaches B9b (E54). A submission that takes no task (it has a task or an outcome already,
  or is unknown) gets none: the source event is marked processed, a WARN line with ids is logged, nothing is retried.
  `round` = the submission's `seq`, the taker's n-th submission (CI-A-013 (2)), copied, never interpreted.
  `bounty.published` with `mode=ai` gives `ai.verify_requested` with `attempt=1` (FR-BT-11), its task recorded on the
  bounty in the same transaction through `bounty.RecordVerifyTask` (CI-A-028 (1)); a bounty that takes no task (not
  an AI bounty in `open` or `in_progress`, or unknown) gets none, with the same WARN line. Attempts 2 and 3 are
  `ai-result-handler`'s, on the transaction that applies B7 (`verifyTasks.NextVerify`, `cmd/worker/ai_verify_task.go`,
  CI-D-016 (1)); the hook is **not wired yet** (it waits for a1's `NextVerifyAttempt`), so until then a B7 on an AI
  bounty sends no next attempt and the bounty is refunded at its deadline. Whether to dispatch is decided by `processed_events`, never by
  `bounties.ai_verify_task_id` being NULL (CI-A-030 (1)). Other events write nothing.
- **Verify results** (`cmd/worker/ai_result_verify.go`, agent D): `ai-result-handler` passes `ai.verify_completed`
  and the `ai.task_failed` of a verify task to `aiVerifyHandler`, which checks the payload's shape (keys, types,
  required keys, ids, status, model, counts; else `kafka.Permanent`), reads `VerifyConfig` before the transaction and calls `bounty.Service.ApplyVerifyResult`
  (status `ok`, as UTrust AI, `adapters.AIUserID`) or `FailVerifyTask` (status `failed`, `ai.task_failed`) on the
  transaction of its `processed_events` row. `ErrVerifyMismatch` and `ErrVerifyInvalid` are permanent. The content of
  the evidence (count, lengths, stance, a missing field, a non-http URL) and of `process` is the bounty module's to
  judge: what breaks it is B3b there (CI-A-028 (5), CI-A-030 (3)), not a skip that would freeze the reward until the
  deadline.

## Limits (see CI-D-002)

- Plain pgx SQL, not sqlc (`sqlc.yaml` is not this package's file; no `sqlc` binary in the sandbox).
- Order is `seq` (migration 0004, CI-D-002 (7)); before 0004 it was `created_at, ctid`. `seq` is taken at INSERT.
  When the writers hold an exclusive lock on the aggregate row (bounty: `FOR UPDATE` or a versioned `UPDATE`), one
  aggregate's rows are relayed in the order of its changes, even when the later transaction began first
  (`created_at` is that transaction's start). Writers that only take `FOR SHARE` (`vote.cast`,
  `evidence.submitted`, `comment.created` on the claims row) do not block each other: their rows go out in commit
  order, which can differ from `seq` order. Those events do not depend on each other's order.
- Two cases from before 0004 can still put one key out of order: a row whose headers do not decode stays pending
  while later rows of its key in the same batch are sent, and an oversize row is skipped while later rows of its key
  go out. Both are rows the outbox writer never produces. The consumer DLQ (NFR-MQ) does not change the relay;
  holding back the rest of such a key is still open (`docs/deferred.md` row 9, a3).
- A single row over 900 KiB is never claimed (ERROR log, left pending); a row whose headers do not decode fails
  alone. Neither stalls the other rows. A metadata error for one topic still fails the whole batch.
- `outbox_events` rows marked `sent` are never deleted yet (index `idx_outbox_sent_cleanup` is ready for a cleanup job).
- Metrics (CI-O-010): `outbox_pending`, `kafka_consumer_lag` and `yt_kafka_dead_letters_total` are exported by
  `platform/metrics`; the alert rule on dead letters is the owner's (`docs/deferred.md` row 24). Every dead letter
  is still an ERROR line `kafka message dead-lettered`. ai-service dead-letters `ai.tasks` itself
  (`ai-service/yt_ai/engine.py`, agent D) and is not counted here (its metrics are row 54).

## Tests

`go test ./internal/platform/kafka ./cmd/worker` (unit, fakes) and `make test-int` (PostgreSQL; the
`RealKafka` and `EndToEnd` cases also use the namespace's Kafka through `YT_TEST_KAFKA_BROKERS`). Every test that
drives a relay holds a test-only advisory lock, so parallel test packages do not send each other's rows.

Rule 3 (`infra_test.go`, fake clock, no sleeping): `TestNfrMq_InfrastructureList` (every row of the table above,
both sides), `TestNfrMq_InfrastructureRealClients` (the errors a real pgx pool, pgconn, go-redis and net/http return
for a closed port, wrapped), `TestNfrMq_InfraOutageLongerThanRetriesDeadLettersNothing` (PostgreSQL down for 5
minutes: nothing dead-lettered, 3 messages applied once and in order, 1 s, 5 s, 30 s then every 30 s, one WARN line
per minute), `TestNfrMq_CountedErrorDeadLetteredAfterThreeRetriesDespiteInfraBetween`,
`TestNfrMq_DeadlineAfterSendCounts`, `TestNfrMq_WrappedConnectionErrorIsRecognised`,
`TestNfrMq_InfraWaitEndsOnShutdownWithoutCommit`; with `-tags integration`,
`TestNfrMq_IntegrationDeadlineAfterSendIsNotInfrastructure` (a real `statement_timeout` and a context deadline
during `pg_sleep` both count).

**Test database must not be a database a real relay serves.** The relay tests' fake producers mark every pending
row in the database `sent` without publishing it. In the agent sandbox `YT_TEST_PG_DSN` is the namespace's own
database, so do not expect dev events written there before a test run to reach Kafka; in CI the database is
throw-away.

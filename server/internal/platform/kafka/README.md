# internal/platform/kafka: outbox relay, consumer loop, kafka-go adapters

Written by agent D (a3) on 2026-12-22, when the owner pulled the relay and `ai-task-dispatcher` forward from M5. The
open questions are in `docs/contract-issues.md` CI-D-002. `kafka.go` (the `Ping` readiness check) belongs to A and
is unchanged.

| File | What |
|---|---|
| `message.go` | `Message`, `Record`, the `Producer` and `Fetcher` interfaces, `Permanent`, `RetryDelays` (1 s, 5 s, 30 s), `Sleep` |
| `client.go` | `Writer` (kafka-go, acks=all, murmur2 = the same partition as aiokafka, no auto-create) and `Reader` (group reader, manual commit, new group starts at the earliest offset) |
| `relay.go` | `Relay`: `outbox_events` → Kafka |
| `consumer.go` | `Consumer`: fetch → handler → commit; retry transient errors; dead-letter what still fails, or can never be applied |
| `dlq.go` | `DeadLetter` (the `<topic>.dlq` message), `ReplayMessage` and `Replayer` (`make dlq-replay`), added by agent A (a1) for NFR-MQ |

Jobs that use it (`cmd/worker`, registered from `init`): `outbox-relay` (`relay_job.go`) and `ai-task-dispatcher`
(`ai_dispatch_job.go`: `bounty.submitted` → one `ai.precheck_requested`; `bounty.published` with `mode=ai` → one
`ai.verify_requested`).

## Guarantees

- **Relay.** One pass = one transaction: `pg_try_advisory_xact_lock` (one active relay; a second worker is a hot
  standby, so two relays never send one key out of order), claim the oldest pending rows `FOR UPDATE`, produce,
  mark the acknowledged rows `sent` and count `attempts` on the others, commit. A batch stays under 100 rows and
  900 KiB, so kafka-go sends one produce request per partition: one key's rows succeed or fail together.
  Kafka down → rows stay `pending` and are sent once Kafka is back (nothing lost). Crash after the broker's ack and
  before the commit → the row is sent again, byte for byte (same `event_id`); consumers dedupe on `event_id`.
- **Consumer.** One message at a time; the offset is committed only after the handler's transaction committed. A
  transient error is retried after 1 s, 5 s and 30 s without a commit (nothing lost; the partition waits). With
  `DLQ` set (every worker consumer: `DLQ: d.DLQ`, NFR-MQ) a message that still fails after the third retry, and a
  `Permanent(err)` one at once, goes to `<topic>.dlq` with the same key, value and headers plus `x-error`,
  `x-attempts`, `x-group`, `x-original-topic`, `x-original-partition`, `x-original-offset` (the header names
  ai-service uses too). Its offset is committed only after the dead-letter topic acknowledged it; a failed
  dead-letter publish is retried every 30 s without a commit. It is logged at ERROR with its position, never its
  value. Without `DLQ` (tests, tools) the consumer keeps the pre-M5 behaviour: retry every 30 s, log and skip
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
- **After an outage.** A database outage longer than the retries (about 36 s) sends what the consumers read meanwhile
  to the dead-letter topics, as rule 3 says; they do not catch up by themselves. Run `make dlq-replay` for each
  topic whose consumers logged `kafka message dead-lettered` (question to the owner: CI-A-017).
- **Order after a dead letter.** A dead-lettered message no longer blocks its partition, so later messages of its
  key can be applied before it is replayed. Handlers read state from PostgreSQL, never from event order (rule 4).
- **Dispatcher.** `processed_events (ai-task-dispatcher, event_id)` and the task's outbox row are written in one
  transaction, so a redelivered source event writes nothing. A pre-check task is recorded on its submission in that
  same transaction through `bounty.RecordPrecheckTask` (CI-A-013 (1)), so the `ai.task_failed` of the task, which
  carries only the `task_id`, reaches B9b (E54). A submission that takes no task (it has a task or an outcome already,
  or is unknown) gets none: the source event is marked processed, a WARN line with ids is logged, nothing is retried.
  `round` = the submission's `seq`, the taker's n-th submission (CI-A-013 (2)), copied, never interpreted.
  `bounty.published` with `mode=ai` gives `ai.verify_requested` (unused until the AI-agent batch); other events write
  nothing.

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
- No Prometheus metrics yet (`outbox_pending`, `kafka_consumer_lag`, DLQ size); the relay logs counts and every
  dead letter is an ERROR line `kafka message dead-lettered`, which is the alert until observability (P1+) exists.

## Tests

`go test ./internal/platform/kafka ./cmd/worker` (unit, fakes) and `make test-int` (PostgreSQL; the
`RealKafka` and `EndToEnd` cases also use the namespace's Kafka through `YT_TEST_KAFKA_BROKERS`). Every test that
drives a relay holds a test-only advisory lock, so parallel test packages do not send each other's rows.

**Test database must not be a database a real relay serves.** The relay tests' fake producers mark every pending
row in the database `sent` without publishing it. In the agent sandbox `YT_TEST_PG_DSN` is the namespace's own
database, so do not expect dev events written there before a test run to reach Kafka; in CI the database is
throw-away.

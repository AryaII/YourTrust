# internal/platform/kafka: outbox relay, consumer loop, kafka-go adapters

Written by agent D (a3) on 2026-12-22, when the owner pulled the relay and `ai-task-dispatcher` forward from M5. The
open questions are in `docs/contract-issues.md` CI-D-002. `kafka.go` (the `Ping` readiness check) belongs to A and
is unchanged.

| File | What |
|---|---|
| `message.go` | `Message`, `Record`, the `Producer` and `Fetcher` interfaces, `Permanent`, `RetryDelays` (1 s, 5 s, 30 s), `Sleep` |
| `client.go` | `Writer` (kafka-go, acks=all, murmur2 = the same partition as aiokafka, no auto-create) and `Reader` (group reader, manual commit, new group starts at the earliest offset) |
| `relay.go` | `Relay`: `outbox_events` → Kafka |
| `consumer.go` | `Consumer`: fetch → handler → commit; retry transient errors; log and skip a message that can never be applied |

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
  transient error is retried after 1 s, 5 s and 30 s, then every 30 s, without a commit (nothing lost; the partition
  waits). `Permanent(err)` (the message can never be applied) is logged at ERROR with its position, never its value,
  and committed, so it does not block the partition. The dead-letter queue stays in M5 (CI-D-002 (8)). A shutdown
  never commits a message it did not finish.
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
  go out. Both are rows the outbox writer never produces; holding back the rest of such a key is left for M5 with
  the DLQ.
- A single row over 900 KiB is never claimed (ERROR log, left pending); a row whose headers do not decode fails
  alone. Neither stalls the other rows. A metadata error for one topic still fails the whole batch.
- `outbox_events` rows marked `sent` are never deleted yet (index `idx_outbox_sent_cleanup` is ready for a cleanup job).
- No Prometheus metrics yet (`outbox_pending`, `kafka_consumer_lag`); the relay logs counts.

## Tests

`go test ./internal/platform/kafka ./cmd/worker` (unit, fakes) and `make test-int` (PostgreSQL; the
`RealKafka` and `EndToEnd` cases also use the namespace's Kafka through `YT_TEST_KAFKA_BROKERS`). Every test that
drives a relay holds a test-only advisory lock, so parallel test packages do not send each other's rows.

**Test database must not be a database a real relay serves.** The relay tests' fake producers mark every pending
row in the database `sent` without publishing it. In the agent sandbox `YT_TEST_PG_DSN` is the namespace's own
database, so do not expect dev events written there before a test run to reach Kafka; in CI the database is
throw-away.

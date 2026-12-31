# events/ — Kafka topics, domain events, telemetry

Contract files, owner-only. Check them with `make contract-check` (runs `tools/contract_check.py`).

| File | What |
|---|---|
| `topics.yaml` | 7 topics: key, producers, consumer groups and which events each group handles. Consumer groups are named here; code must use these names. |
| `schemas/envelope.v1.json` | Wrapper of every **domain** message: `event_id` (uuid, dedupe key), `event_type` (`noun.verb_past`), `event_version`, `occurred_at`, `aggregate_type`, `aggregate_id`, `request_id`, `producer`, `payload`. |
| `schemas/domain-events.v1.json` | 35 event types with payload schemas (one `oneOf` branch each; `x-topic` says which topic). |
| `schemas/telemetry.v1.json` | 27 telemetry events from spec chapter 12 (26 listed there + `login_prompted`). Common fields at top level, event fields under `props`. |
| `examples/*.examples.json` | One valid example per event type. Use them as test fixtures in Go, Python and TypeScript. |

## The 7 topics

| Topic | Key | Carries |
|---|---|---|
| `claim.events` | `claim_id` | claims, evidence, votes, comments, review panels and review arbitration |
| `bounty.events` | `bounty_id` | bounty lifecycle and bounty arbitration |
| `ledger.events` | `ref_id` | ledger postings, top-ups, reconciliation |
| `ai.tasks` | `aggregate_id` | requests to the Python ai-service |
| `ai.results` | `aggregate_id` | results coming back from the ai-service |
| `notify.events` | `user_id` | notifications to write |
| `telemetry.events` | `event_id` | client and server telemetry (CI-012: the architecture document's topic table did not list this topic; it now does) |

## Rules

1. **Producers**: write the outbox row (`outbox_events`) in the same transaction as the business change. The relay publishes to Kafka with `key = partition_key`. Never publish to Kafka directly from a request handler (except `telemetry.events` from `POST /api/v1/events`, which is best-effort by design).
2. **Consumers**: one transaction = `INSERT INTO processed_events (consumer_group, event_id)` + the effect. If the insert conflicts, skip the message and commit the offset. Commit the offset only after the transaction commits.
3. **Retry / DLQ** (CI-A-017): a handler error is one of three kinds. **Permanent** (the message can never be applied: bad payload, unknown shape, a rule that will not change): to `<topic>.dlq` at once. **Infrastructure** (the consumer cannot reach its own dependency at all: PostgreSQL, Redis, Kafka, Elasticsearch, MinIO, the ai-service or the model provider: connection refused or reset, DNS failure, a timeout while connecting, the dependency or this process shutting down, HTTP 502/503/504 from a gateway; from the model provider also HTTP 429 and 500, because rate limits and quota are per account (CI-D-020 (1))). The test is: would any message fail in the same way right now? A deadline that passes **after the request was sent** (a query, a model call) is not on the list and counts, because it can be caused by this one message (CI-D-006 (3)); the price is that a dependency which accepts connections and then hangs dead-letters messages after 3 retries, which `make dlq-replay` repairs: retried without limit and **not counted**, with backoff 1 s, 5 s, 30 s and then every 30 s; the partition waits, so after the outage the consumer catches up by itself and nothing is dead-lettered. **Any other error** counts: 3 retries with backoff 1 s, 5 s, 30 s, then `<topic>.dlq`. The list of infrastructure errors is closed and lives in one function per language; an error that is not on it counts, so a bad message can never hold a partition for ever. While a consumer waits on infrastructure it logs one WARN line per minute with the group, topic, partition and the dependency. A dead letter carries headers `x-error`, `x-attempts`; the offset is committed only after the dead letter is acknowledged. Raise the DLQ-size alert (a metric once observability exists; until then one ERROR line per dead letter). DLQ messages are replayable (`make dlq-replay TOPIC=<topic>.dlq`).
4. **Ordering**: guaranteed per partition key only. A consumer that needs state from another aggregate reads PostgreSQL, not the event order.
5. **Schema changes**: adding an optional field → edit the schema first, keep `event_version: 1`, producers and consumers update together (CI runs the example check). Removing, renaming or retyping a field → new `event_version`, add a parallel `oneOf` branch, support both versions for one release. Ask the owner via `docs/contract-issues.md` before touching anything here.
6. **Payload content**: ids, enums and numbers; no free text from users except where a field below says so (`ai.*_completed` summaries and evidence bodies). **Never** put passwords, tokens, emails, phone numbers, full IPs or certification materials in any event; telemetry never carries vote values, evidence text, search keywords (only `keyword_length`) or the skip-domain list.

## Telemetry specifics

- Client events (`client` = `plugin` or `web`) enter through `POST /api/v1/events` (max 50 per request, guests allowed, Nginx rate limit by IP). The server validates each event against `telemetry.v1.json`; unknown names, wrong `client` for the event, or non-conforming `props` are **dropped and counted** (metric `yt_telemetry_dropped_total{reason}`), never an error to the caller; the response is `202 {accepted, dropped}`.
- Server events (`client = server`) are produced by services via the outbox (or by `telemetry-bridge` consumers turning domain events into telemetry events) and may not be sent by clients.
- Domain event → telemetry event: `bounty.published` → `bounty_published` (`telemetry-bridge`, CI-042) and `claim.created` → `claim_created` (`telemetry-bridge-claims`, CI-B-001). `user_registered` will come from a `user.registered` domain event (decided in CI-043 (6); the schema and the topic are not in the contract yet, see CI-O-001).
- `arbitration_opened` / `arbitration_closed` carry `kind`: the `telemetry-bridge` group on `bounty.events` emits `kind=bounty` (from `arbitration.*`), the `telemetry-bridge-claims` group on `claim.events` emits `kind=review` (from `review.arbitration_*`). Review arbitration events never carry points.
- `user_id` is null for guests; `anon_id` is the client-generated UUID v4 and is never linked to an account (spec FR-AC-8).
- Storage: `telemetry-writer` batches into the partitioned table `telemetry_events` (`ON CONFLICT DO NOTHING` on `(event_id, event_time)`), a daily job fills `telemetry_daily_summary` and drops partitions older than 90 days.
- The `bounty_status_changed.reason` enum is the full set of reason codes in `docs/state-machines.md` §1 (the spec's six-value list was incomplete: contract-issues CI-004; the PRD now lists the full set and `make contract-check` compares the three places).

## Synchronous AI call

"AI 帮我判断" (FR-PL-6, P1) is not on Kafka: `POST /claims/lookup/judge` calls ai-service over HTTP with a 8 s timeout (contract: `api/ai-service.openapi.yaml`), returns `ok | timeout | unavailable`, and never blocks the lookup result.

# internal/telemetry — the telemetry path (NFR-EVT)

Owner: agent D (a3). Spec: PRD chapter 12 (埋点); contracts: `api/openapi.yaml` `postEvents`,
`events/schemas/telemetry.v1.json`, `events/topics.yaml` `telemetry.events`, migration 0001 `telemetry_events`.

```
client ──POST /api/v1/events──▶ api (Ingest: validate, set user_id/received_at) ──▶ <ns>.telemetry.events (key event_id)
server events (telemetry bridges, A/B) ──outbox──────────────────────────────────────▶ <ns>.telemetry.events
<ns>.telemetry.events ──group telemetry-writer (worker)──▶ telemetry_events (partitioned by UTC day on event_time)
worker job telemetry-partitions (hourly): create days ahead, move stray rows out of the default partition, drop days past telemetry.retain_days
```

## `POST /api/v1/events` (module.go, ingest.go)

- Guests and users (`security: [{}, bearerAuth]`; a token that is sent must be valid, else 401). Nginx limits by IP (429).
- 400 `VALIDATION_FAILED` only when the body is not a `TelemetryBatch`: not a JSON object, no `events` array, 0 or
  more than 50 items, more than 256 KiB.
- Each item is judged alone; a bad item never fails the call. It is **dropped and counted** (PRD 12.3 step 3) when:
  `unknown_event` (name not in the schema), `invalid` (does not match its schema branch, or not an object),
  `server_only` (the event's `x-clients` has neither `plugin` nor `web`), `out_of_range` (`event_time` before the
  start of the UTC day today − `telemetry.retain_days`, or more than 24 h after now: CI-D-013 (1); if the retention
  cannot be read within 200 ms only the 24 h rule applies, for 30 s without reading again, and the partition job
  removes the rest; server events come through the outbox and never meet this check), `queue_unavailable` (Kafka did not
  acknowledge it within 2 s, or no broker is configured).
- Before validation the server removes any `user_id` and `received_at` from the item, then sets `user_id` from the
  token (absent for a guest) and `received_at` = now (UTC). The answer is always 202 `{accepted, dropped}`.
- One INFO line per call that dropped something: counts per reason. Values (props, ids, anon_id) are never logged.

**What the clients send (for C, the web site and the side panel):** an object `{"events": [...]}` with 1 to 50 events,
each with `event_id` (a fresh UUID; a retry resends the same `event_id` and `event_time`, and the server stores it once), `event_name` (PRD 12.2),
`event_time` (RFC 3339, the moment it happened, unchanged on retry), `client` (`plugin` or `web`), `props` (exactly the
fields of the event, nothing more), and optionally `anon_id` (v4 UUID, lower case), `session_id` (≤ 64), `app_version`
(≤ 32). Send the access token when signed in. A dropped event is not retried; a failed request (network, 429, 5xx) is
retried up to 3 times (PRD 12.3).

**Server events (for A and B, the telemetry bridges):** produce to `telemetry.events` through the outbox, with
`client: "server"`, key = `event_id`, value = the event object itself (no envelope), `user_id` and `request_id` when
known. The writer validates them with the same schema and drops what does not match.

## telemetry-writer (writer.go)

Reads up to 500 messages (or what came within 1 s), validates each, inserts the valid ones in **one statement**
(`InsertEvents`: `jsonb_to_recordset`, `ON CONFLICT DO NOTHING` on `(event_id, event_time)`), then commits the last
offset of each partition. If that insert fails for any reason, the batch is handled again **one message at a time
through `kafka.Consumer.Process`**, so rule 3 of `events/README.md` applies exactly: an infrastructure error is
retried without limit and not counted; a SQLSTATE class 22 error (PostgreSQL refuses the value, e.g. year 0000) is
`Permanent` and dead-lettered at once; any other error counts and is dead-lettered to `telemetry.events.dlq` after
3 retries. Duplicates (redelivery, a client retry, the same id twice in a batch) are written once.

## Partitions (partitions.go)

`telemetry_events` is `PARTITION BY RANGE (event_time)` with a `DEFAULT` partition. Every hour (and at start) the job:

1. creates `telemetry_events_pYYYYMMDD` for today and the next 3 **UTC** days, and for every day within the
   retention that has rows in the default partition (a late event, or one that arrived before its day existed);
2. creating a day moves that day's rows out of the default partition in the same transaction (PostgreSQL refuses
   the new partition otherwise): lock the default partition, `CREATE TABLE … (LIKE telemetry_events …)`, copy,
   delete, `ATTACH PARTITION`;
3. drops the partitions of days before today − `telemetry.retain_days` (`config_params`, migration 0014, 90 by
   default; read on every run, CI-D-013 (2)), and deletes default-partition rows older than that. If the value
   cannot be read or is outside 1..3650, the run changes nothing and fails (retried next hour): it never drops
   partitions with a guessed number.

Every change runs under one advisory lock and re-checks the catalogue inside it, so two workers do the work once.
The DDL is constant SQL (`TestNfrSec_SQLIsParameterised`): the day goes in as a `$1` value through
`set_config('yt.telemetry_day', …)` and a `DO` block derives the name and bounds with `format('%I', '%L')`.
postEvents no longer accepts far-future client events (CI-D-013 (1)); a server event with a far-future
`event_time` still waits in the default partition until its day is within reach.

## The schema (schema.go, schema_gen.go)

`schema_gen.go` holds `events/schemas/telemetry.v1.json` byte for byte (`go:embed` cannot reach outside the Go
module). After the owner changes the schema, run `cd server && go generate ./internal/telemetry`;
`TestNfrEvt_SchemaIsTheContract` fails until then. `schema.go` implements exactly the keywords the contract uses
(`type`, `properties`, `required`, `additionalProperties: false`, `unevaluatedProperties: false`, `oneOf`, `const`,
`enum`, `pattern`, `format` uuid/date-time, `maxLength` in characters, `minimum`, `maximum`, `$ref` to `#/$defs/…`)
and refuses to compile a schema with any other keyword. Number literals longer than 64 characters or with an
exponent beyond ±400 are refused before parsing. `date-time` uses Go's RFC 3339 parser, a little stricter than the
RFC: a lower-case `t`/`z` and the leap second `:60` are refused. A validation error names the path and the rule;
for an extra key it names the object, never the key (a client-chosen key could hold data).
The partition DDL sets `lock_timeout = 5s`: behind a long read on `telemetry_events` it fails and retries next hour
instead of making the writer queue. A writer insert that waited on the default partition while its day was being
created can fail its partition check (23514); the batch then goes one by one and that row succeeds on its retry.

Cross-check (2026-12-27): the 793 cases of `corpus()` in `schema_test.go` (each event's valid sample and boundaries,
one mutation per rule) were validated once with the Python reference `jsonschema` 4.23, Draft 2020-12 with its format
checker. 766 agree; the other 27 are the "event_time not RFC 3339" case, which Python accepts only because its
`date-time` check needs the optional package `rfc3339-validator`, not installed. To repeat it:
`YT_TELEMETRY_CORPUS_OUT=/tmp/corpus.json go test -run NfrEvt_Validator ./internal/telemetry`, then validate each
`value` of the file against the contract with `Draft202012Validator(schema, format_checker=FORMAT_CHECKER)`.

## Tests

`make test-fr FR=NFR-EVT` (unit) and `go test -tags integration -run NfrEvt ./internal/telemetry` (PostgreSQL,
and Kafka for the end-to-end case when `YT_TEST_KAFKA_BROKERS` is set). The partition tests move the clock to
2040–2049 and clean those years up; a clock that far ahead also applies the 90-day retention to the real days of
the test database, as the job would.

Not here: the daily summary table `telemetry_daily_summary` (PRD 12.3 step 6; deferred, `docs/deferred.md` row 41,
CI-D-013 (3)), a backlog metric (observability, P1+).

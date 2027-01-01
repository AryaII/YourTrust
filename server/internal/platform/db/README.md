# platform/db — pool, transactions, migrations, statement counting

Owner: A. `Open` builds the pgx pool, `InTx` runs one READ COMMITTED transaction, `Migrate` runs golang-migrate.

## Statements per request (CI-O-007)

`Open` installs `db.Tracer` on every connection of the pool (and `testenv.PG` installs it on the test pool).
`httpx.AccessLog` puts a `db.Stats` into each request's context, and the request line of the log carries
`db_queries` (statements counted) and `db_ms` (time waited for them, summed; milliseconds with three decimals).
`latency_ms` on the same line has the same unit and precision since CI-D-017 (6) (whole milliseconds before), so
`db_ms / latency_ms` is meaningful on a fast route.
`testenv.Statements(t, fn)` counts the same way around a block of a test.

### What db_queries counts

The rules are fixed: other modules' tests compare these numbers. `stats_integration_test.go` has one test per rule.

| Sent | Counts |
|---|---|
| `Exec`, `Query`, `QueryRow` on the pool, a connection or a `pgx.Tx` | 1 each, also when it fails |
| `BEGIN`, `COMMIT`, `ROLLBACK` (pgx sends them with `Exec`) | 1 each, so `db.InTx` with one statement inside counts 3 |
| `SendBatch` | 1 per statement queued in the batch, counted when the batch starts, so also the statements a failing batch never ran (a batch stops at its first error, and pgx may fail it while preparing, before any runs); its time is counted once, for the whole batch |
| `CopyFrom` | 1 |
| the prepare pgx does by itself for its statement cache | 0: it depends on whether that connection has prepared the statement before, so counting it would change the number from run to run |
| connecting, the pool's health check, `pool.Ping` | 0 |
| a statement run with a context that does not carry the `Stats` (`context.Background()`, a context made in a goroutine, `*gin.Context` instead of `c.Request.Context()`) | 0 |

A `Stats` opened inside another one (a test's `testenv.Statements` around an HTTP request) counts into both.

### What db_ms is

The time from the start of each counted statement to its end, summed over the statements, so two statements that
run at the same time count twice. For `Query` the end is when the rows are closed, so the time spent scanning the
rows is included. A batch counts from `SendBatch` to `Close`. It includes the network round trip.

### What it costs

Outside a request (worker jobs, consumers) the tracer looks up one context value and returns. In a request it adds
one context value, one compare-and-swap and two atomic additions per statement (about 113 ns and 2 allocations;
outside a request about 4 ns; `BenchmarkTracer`). The measured cost on a loaded route is in
`docs/perf/entries/20261229-a-ledger-db-tracer-cost.md`.

The tracer never reads or keeps the SQL text or the arguments.

## Readiness probe (`OpenProbe`, CI-A-034)

`OpenProbe(dsn)` gives the `postgres` check of `/readyz` (`cmd/api`, `cmd/worker`) its own pgx pool of at most one
connection (`application_name` `yt-readyz`), outside the request pool and without the statement tracer. It answers
only "can PostgreSQL be reached"; a full request pool shows in `db_pool_connections`, not here.

- It connects lazily: `OpenProbe` opens no connection and does not fail when the database is down.
- Each connection attempt is bounded by `YT_READY_TIMEOUT` (the second argument), unless the DSN's
  `connect_timeout` is shorter. pgxpool connects on a context cut off from the caller's deadline, so `/readyz`
  returning at its deadline does not end the attempt; without the bound an attempt to a host that drops packets or
  accepts and never answers would hold the probe's only slot and keep `/readyz` at 503 after the database is back
  (`TestCI_A_034_ProbeConnectAttemptIsBounded`; the DSN of `.env.example` has no `connect_timeout`).
- It comes back by itself after a PostgreSQL restart. pgxpool destroys a connection that broke during a statement
  when it is released and pings one idle for more than a second before handing it out; a connection that broke
  less than a second after its last use fails its first statement, so `Probe.Ping` tries once more on a new
  connection while the deadline allows (`TestCI_A_034_ProbeReconnects_Integration` ends the connection with
  `pg_terminate_backend`, the same FATAL 57P01 a restart sends; without the second try the first `/readyz` after it
  was 503).

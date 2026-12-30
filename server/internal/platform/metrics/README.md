# platform/metrics — the Prometheus export (CI-O-010)

`docs/conventions.md` §8 is the contract. One registry per process (`metrics.Registry`), served as `/metrics` in the
Prometheus text format on a listener of its own at `YT_METRICS_ADDR` (empty = off, the default), by the API server
and by the worker. It is never mounted on the API engine (`TestMetrics_NotServedOnTheAPIEngine`), so no Nginx route
reaches it; bind it to `127.0.0.1` or the compose network. Unlike pprof (`platform/debugsrv`) it is allowed in every
`YT_ENV`. The listener answers `/metrics` and nothing else.

## Metrics

| Name | Type | Labels | Where it is set |
|---|---|---|---|
| `http_requests_total` | counter | `route`, `method`, `status` | `httpx.AccessLog`, same values as the request line |
| `http_request_duration_seconds` | histogram | `route`, `method` | `httpx.AccessLog`; buckets 1, 2.5, 5, 10, 25, 50, 100, 200, 500 ms, 1, 2.5, 5 s |
| `db_pool_connections` | gauge | `state` = `acquired`, `idle`, `constructing`, `max` | `RegisterPool`, read from `pool.Stat()` at scrape time (no query); API server and worker |
| `outbox_pending` | gauge | — | worker only (`cmd/worker/main.go`): `outbox.CountPending` at scrape time on the partial index of pending rows, within 3 s; absent from a scrape whose read failed |
| `kafka_consumer_lag` | gauge | `group`, `topic` | `kafka.Consumer` (worker), see `platform/kafka/README.md` |
| `yt_kafka_dead_letters_total` | counter | `group`, `topic` | `kafka.Consumer` (worker), once per dead-letter publish the `<topic>.dlq` topic acknowledged (a failed commit after it can redeliver the message and count it again, matching the second copy in `.dlq`); `group` is the plain consumer group of `events/topics.yaml`, `topic` the source topic as consumed (same value as `kafka_consumer_lag`: plain in CI and production, with the process's `YT_NS` prefix in dev). ai-service's own dead letters are not counted here (row 54 of `docs/deferred.md`) |
| `state_transition_failures_total` | counter | `machine`, `from`, `to` | the module of the machine: `bounty` (`internal/bounty/README.md`) and `topup_order` (`internal/ledger`, a callback on a closed or expired order) today; arbitration waits for CI-A-033 |
| `cache_requests_total` | counter | `cache`, `result` = `hit`, `miss` | `CacheResult`, called by the module that reads the cache |
| `ledger_reconcile_diff` | gauge | — | worker, after each reconciliation run (differences found; a failed run keeps the last value); registered at the first run, so it is absent before (never a 0 that reads as consistent) |
| `go_*`, `process_*` | | | Go's runtime and process collectors |

**Labels take values from closed sets only.** `route` is the route template (`c.FullPath()`), or `unmatched` for a
path that matches no route; `method` is one of GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS, else `OTHER`; `status`
is the status code. Never an id, an e-mail address, a URL or an error message.

## Cache names (`cache_requests_total{cache}`)

Each module that reads a cache picks a fixed name and lists it in its own README. Names in use:

| `cache` | Owner | What one hit or miss is |
|---|---|---|
| `config_params` | `platform/params` | one value read through `params.Reader` (30 s in-process cache); a miss queries `config_params` |

## API for the modules

- `metrics.CacheResult(cache string, hit bool)`
- `metrics.StateTransitionFailure(machine, from, to string)` — state names of `docs/state-machines.md`
- `metrics.SetConsumerLag(group, topic string, lag int64)`, `metrics.DeadLetter(group, topic string)`,
  `metrics.SetReconcileDiff(n int)` (platform and worker)
- `metrics.GaugeFunc(name, help, read, log)` — a gauge computed at scrape time; register a name once per process
- `metrics.RegisterPool(pool)` — once per process
- `metrics.Value(name string, labels map[string]string) float64` — **for tests**: the current value of one counter
  or gauge series (0 when it does not exist). The registry is shared by the whole test binary, so compare the value
  before and after the code under test, never an absolute number.

A module that needs a metric of its own names it in its README and in the PR (§8).

## Tests

`go test ./internal/platform/metrics/` (listener off when empty, listen error at start, route template and never the
raw id after a request, closed labels for an unmatched path and an unknown method, not on the API engine, only
`/metrics` on the listener, every named metric, the dead-letter counter, scrape-time gauges absent on error, pool states).
`cmd/worker/metrics_integration_test.go` scrapes the worker's listener with a real pool (`outbox_pending`,
`db_pool_connections`).

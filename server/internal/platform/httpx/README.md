# platform/httpx

The Gin engine every module mounts on (`NewEngine`, `Mount`): request id, the JSON access log (route template,
status, `latency_ms`, `db_queries`, `db_ms`), panic recovery, the standard error body and the health endpoints.

## Errors (`WriteError`)

| What the handler passes | Status and code |
|---|---|
| a `*yterr.Error` (module or platform error, wrapped or not) | its own status and code |
| any other error | 500 `INTERNAL` |
| an error that would be 500 `INTERNAL` and is a timeout (below) | 503 `SERVICE_UNAVAILABLE` "服务暂时不可用，请稍后重试" |

A timeout (CI-O-016) is an overload, not a bug, so its status (and the `status` label of `http_requests_total`) must
not say 500 (the level of its access log line: next section). A timeout is:
- `context.DeadlineExceeded` anywhere in the chain: a deadline ended the wait for a pool connection (pgxpool returns
  the bare context error when `Acquire` gives up) or cut off a running statement (pgconn wraps the context error);
- `context.Canceled` while the request's own context is done: the client, or Nginx at `proxy_read_timeout` (30 s),
  went away while the request waited. A `context.Canceled` while the client is still there stays 500: something of
  ours cancelled it.

A module's own error (404, 409, …) keeps its status even when its cause is a deadline. Nothing else is mapped:
`statement_timeout` (SQLSTATE 57014) is not set anywhere today and would stay 500; a refused PostgreSQL connection
(`*pgconn.ConnectError`, e.g. 53300 too many clients) stays 500 too.

Trade-off: the self-made deadlock of `AGENTS.md` §8 (a second pool connection taken inside a transaction) ends the same
way, in a pool-wait deadline, so in production it now shows as 503, not 500. The write-path tests (pool of 2, 12
concurrent requests) assert exact statuses and still catch it; in production `db_pool_connections` shows it (CI-A-034).

Tests: `TestCI_O_016_WriteErrorMapsTimeouts`, `TestCI_O_016_ClientGoneIsNot500` (unit) and
`TestCI_O_016_PoolWaitIs503_Integration` (a pool of 2 with both connections held, 12 concurrent reads: all 503, then
200 once the connections are back).

## Level of the access log line (`AccessLog`; `docs/conventions.md` §4, CI-B-036 (4))

Below 500: INFO. 500 and every other 5xx: ERROR. A 503 `SERVICE_UNAVAILABLE` written by `WriteError` carries the
key `unavailable`, which says why, and the level follows it:

| `unavailable` | When | Level |
|---|---|---|
| `timeout` | a timeout as above (a deadline in the chain, or the caller gone while it waited): no pool connection in time, a statement or fallback search cut off | WARN |
| `busy` | no timeout, and the error sets `Retry-After`: a module refused the work on purpose because its bound is full (`lookup.ErrLookupBusy`, `claim.ErrSearchBusy`; CI-B-035 (1)) | WARN |
| `dependency` | any other 503 `SERVICE_UNAVAILABLE`: a refused connection (Redis, PostgreSQL, MinIO), a store that is not configured, a failed `/readyz` check | ERROR |

So a dependency that is really down stays ERROR and the ERROR count still alerts; the load-shedding answers of an
overload are WARN and can be counted from the log key `unavailable` (it is not a metric label). A `/readyz` whose
caller (the healthcheck) left before the checks ended reads `timeout`. `Retry-After` is the marker of a planned refusal: a module adds it
only when it asks the client to come back shortly; a module that adds it to a 503 for a dead dependency would be
logged as `busy`. Other codes on 503 (`AI_UNAVAILABLE`) have no `unavailable` key and stay ERROR. Limit: a
dependency that hangs (packets dropped, no refusal) or a PostgreSQL host that cannot be reached (pgconn turns a dial
timeout into `context.DeadlineExceeded`) ends each request in a deadline, so those lines say `timeout`;
what tells it from load is `/readyz` (its own connection, 503 with `failed`, ERROR) and `db_pool_connections`.
The status, the body, the headers and the metrics (`http_requests_total{status}`) do not depend on the level.

Tests: `TestCI_B_036_ExpectedUnavailableIsWarn`, `TestCI_B_036_PanicAndReadyzStayError`, `TestCI_B_036_ReadyzCallerGoneIsWarn` (unit; the first also checks that
`http_requests_total{status}` counts every case),
`TestCI_O_016_PoolWaitIs503_Integration` (the 13 pool-wait 503s are WARN `timeout`) and
`TestCI_B_036_DatabaseDownIsError_Integration` (PostgreSQL refusing connections: ERROR `dependency`).

## Health

- `GET /healthz`: the process is alive; checks nothing.
- `GET /readyz` (CI-A-034): every check passes. `cmd/api` has three: `postgres` (`SELECT 1` on `db.Probe`, a pool of
  one connection outside the request pool), `redis` (`PING`), `kafka` (a broker dial); `cmd/worker` has `postgres`
  only, on its own `db.Probe`. The checks run **in parallel** on one deadline of `YT_READY_TIMEOUT` (default 2 s), so
  the answer takes at most one timeout and stays under the 3 s of the compose healthcheck; a check that has not
  succeeded by then counts as failed, also one that ignores its context. Any failure is 503 `SERVICE_UNAVAILABLE`
  with `details.failed.<name> = "unreachable"`; the response shape did not change. A failed check is logged at WARN;
  when the caller has already left (the healthcheck at its 3 s), one DEBUG line `readiness caller gone` instead.
- What `postgres` means: **PostgreSQL can be reached**, nothing more. A full request pool does not make `/readyz`
  fail (it did before CI-A-034, after waiting the timeout); pool saturation is read from the `db_pool_connections`
  metric (`platform/metrics`). The probe connects lazily (a process whose database is down still starts and answers
  503) and comes back by itself after PostgreSQL restarts (`db.Probe.Ping`, `platform/db/README.md`).

Tests: `TestCI_A_034_ReadyzChecksRunInParallel`, `TestCI_A_034_SlowCheckDoesNotPassTimeout`,
`TestCI_A_034_ReadyzPostgresUnreachable` (refused, and a host that accepts and never answers),
`TestCI_A_034_ProbeConnectAttemptIsBounded` (unit);
`TestCI_A_034_ReadyzWithPoolFull_Integration`, `TestCI_A_034_ProbeReconnects_Integration` (integration). Before and
after: `docs/perf/entries/20270101-a-ledger-readyz-probe.md`.

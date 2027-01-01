# `/readyz`: checks in parallel, `postgres` on its own connection outside the request pool (CI-A-034)
- agent, PR: a-ledger (a1), PR of this batch
- kind: route (§15: the PR says `/readyz` answers sooner and no longer waits for the request pool)
- commits: before 7650bbb → after the commit of this batch
- machine: sandbox a1 (24 CPUs, 19 GB shown; the shared dev PostgreSQL of the owner's host, other agents' namespaces on it)
- data: none (`SELECT 1`); the request pool is a pool of 2 with both connections held by the test
- command: `go test -count=1 -run 'CI_A_034' ./internal/platform/httpx/ -v` and the same with `-tags integration` (the `t.Logf` lines); "before" for the parallel case: the same test against the `httpx.go` of 7650bbb
- runs: 1 per row (a single request each; the times are bounded by the deadline, not by noise)

| | Before | After | Ratio |
|---|---|---|---|
| request pool full (2 of 2 held), timeout 500 ms: status, time | 503 in 501 ms (`postgres` waits for the pool until the deadline) | 200 in 9 ms first call, 1 ms next 4 | — |
| three checks blocked until the deadline, timeout 300 ms | 503 in 902 ms (one after the other: 3 × timeout) | 503 in 301 ms (1 × timeout) | 0.33 |
| one check that ignores its context and hangs, timeout 200 ms | no answer (the test was stopped) | 503 in ≈ 200 ms, only that check in `details.failed` | — |
| PostgreSQL host accepts, never answers, timeout 300 ms | — (the old check took a pool connection: `db.Open` would not have started) | 503 in 301 ms | |
| PostgreSQL connection refused | — | 503 in < 1 ms | |
| connect attempt to a host that accepts and never answers, DSN without `connect_timeout` | — | given up when the 300 ms bound ends (without the bound: still open after 5 s, the test's limit) | |
| first `/readyz` right after the probe's connection was ended (`pg_terminate_backend`) | — | 200 in 8 ms (without the second try of `Probe.Ping`: 503) | |

- not collected: plan, rows, buffers: `SELECT 1`; P95/P99 under load: `/readyz` is not in `perf/config.json`, the healthcheck calls it every 5 s.
- reading: with the defaults (`YT_READY_TIMEOUT` 2 s, three checks) the worst answer was about 6 s, past the 3 s of the compose healthcheck; it is now about 2 s. A full request pool no longer turns `/readyz` to 503; it shows in `db_pool_connections`.
- limits: sandbox run on a shared database; single requests, so these say nothing about capacity. A real PostgreSQL restart was not possible in the sandbox; `pg_terminate_backend` sends the client the same FATAL 57P01.

# A request that waits for a full pool answers 503, not 500 (CI-O-016, a1's part)
- agent, PR: a-ledger (a1), PR of this batch
- kind: status mapping under overload (the brief asks for the statuses of the waiting requests with a pool of 2); no timing claim
- commits: before b3052b9 → after 6c8f97e
- machine: sandbox a1 (24 CPUs, 19 GB shown; the shared dev PostgreSQL of the owner's host, other agents' namespaces on it)
- data: none needed: the statement is `SELECT 1`; what is measured is the wait for a connection
- command: `go test -tags integration -count=5 -run TestCI_O_016_PoolWaitIs503_Integration -v ./internal/platform/httpx/` (the `t.Logf` line), with `httpx.go` of the before commit and of the after commit
- runs: 5 before and 5 after

Pool of 2, both connections held; 12 reads sent at once, each with a 300 ms deadline: 6 on their own bounded context (the shape of claim's page load, `pageLoadTimeout`), 6 on the request context.

| | Before | After |
|---|---|---|
| statuses of the 12 waiting reads (each of the 5 runs) | 500 `INTERNAL` × 12 | 503 `SERVICE_UNAVAILABLE` × 12 |
| test time per run (12 reads waiting 300 ms, then 2 reads) | 0.31–0.33 s | 0.31–0.34 s |
| same route once the 2 connections are released | — (the run stops at the first check) | 200, 200 |

- not collected: latency percentiles (the wait is the deadline in both cases; the change does not touch it); route timings with `make perf-compare` (the effect only shows with the pool full, which the next S1 retest on the host shows).
- reading: before, an overload looked like a bug of ours (500, `http_requests_total{status="500"}`); after, the same wait is 503, which says "try again later". The access log line stays at ERROR (every status ≥ 500 is), so an alert on ERROR lines still fires. How long a request waits is unchanged: the deadline of the module (claim: 2 s) or of the client.
- limits: the 35 087 × 500 of `getClaim` in the retest are explained by reading the code (claim `cache.go`, page load on a 2 s context) and reproduced in shape here, not on the host.

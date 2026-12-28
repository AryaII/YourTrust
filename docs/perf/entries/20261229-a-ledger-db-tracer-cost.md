# What the statement tracer of CI-O-007 costs on the S1 read routes (`db_queries`, `db_ms`)
- agent, PR: a-ledger, PR of CI-O-007 (the number is in the PR title's list; this file was written before the PR existed)
- kind: route
- commits: before 828f123 (merge base, no tracer, no new log fields) → after 83e8084 (tracer on the pool, `db_queries` and `db_ms` on every request line). The review later changed how a batch is counted and made each end hook count once (one compare-and-swap more per statement, about 5 ns in `BenchmarkTracer`); the route runs were not repeated for that.
- machine: sandbox a1, 24 vCPU, 19 GiB, WSL2; the API server and the load driver share these CPUs; PostgreSQL, Redis, Kafka and Elasticsearch are the shared dev middleware on the host (namespace a1), other agents may use them at the same time. Pool: pgx default. Log level info, written to a file, for both builds.
- data: one database for both builds, migration version 0018 (the two commits have the same migrations); `worker seed-perf` with `perf/config.json`: 2 050 users (50 authors), 500 claims; the worker was not running, so the search index of the namespace has no seeded claims
- command: `BEFORE=828f123 AFTER=83e8084 QPS=200 SECS=60 RUNS=3 server/internal/platform/db/testdata/tracer_cost.sh` (the Go baseline driver of `perf/README.md`, scenario `s1_read`; 5 s unmeasured warm-up per run; before and after alternate, tokens re-signed before each run)
- runs: 3 per build, 200 QPS offered for 60 s, 12 000 requests per run, achieved 199.4–199.7 QPS, 0 errors (so no errors by status) and 0 dropped in all six; nearest-rank percentiles of the driver

Per route, median of the three runs (requests and P50/P95/P99), max = the worst of the three; milliseconds:

| Route | requests before / after | P50 before / after | P95 before / after | P99 before / after | max before / after | errors |
|---|---|---|---|---|---|---|
| lookupClaims | 5 935 / 6 046 | 16.0 / 15.4 | 26.1 / 25.5 | 31.3 / 32.1 | 73.4 / 74.6 | 0 / 0 |
| getClaim | 3 045 / 3 000 | 3.6 / 4.3 | 18.8 / 18.5 | 26.6 / 26.6 | 55.7 / 57.9 | 0 / 0 |
| getHotClaims | 1 797 / 1 746 | 4.1 / 3.9 | 9.2 / 9.7 | 14.6 / 14.2 | 56.8 / 34.7 | 0 / 0 |
| searchClaims | 1 206 / 1 171 | 213.1 / 210.9 | 274.2 / 279.1 | 299.7 / 328.5 | 334.4 / 404.2 | 0 / 0 |

Each run, P50 / P99 (before → after, run by run; before and after of one run were taken minutes apart):

| Route | run 1 | run 2 | run 3 |
|---|---|---|---|
| lookupClaims | 16.0/33.8 → 15.5/32.1 | 16.1/31.3 → 15.4/36.7 | 14.6/25.3 → 14.3/28.4 |
| getClaim | 3.6/26.6 → 4.3/26.6 | 3.4/27.0 → 4.3/29.4 | 3.9/21.6 → 2.9/21.4 |
| getHotClaims | 4.1/14.6 → 3.9/14.2 | 4.2/15.3 → 4.3/19.8 | 3.5/12.4 → 3.5/13.4 |
| searchClaims | 213.1/299.7 → 211.8/328.5 | 216.5/303.3 → 210.9/354.6 | 196.8/256.1 → 194.8/249.7 |

Statements per request, from the after build's own request lines (all three runs, `db_queries` / `db_ms`):

| Route | requests | `db_queries` min / median / max | `db_ms` median / P99 |
|---|---|---|---|
| `POST /api/v1/claims/lookup` | 19 669 | 1 / 5 / 11 | 11.9 / 26.5 |
| `GET /api/v1/claims/hot` | 5 758 | 1 / 1 / 9 | 1.3 / 10.3 |
| `GET /api/v1/claims` (search) | 3 859 | 5 / 5 / 12 | 200.6 / 319.9 |
| `GET /api/v1/claims/:claim_id` | 9 714 | 0 / 0 / 14 | 0.0 / 20.9 |

- not collected: server CPU and memory, PostgreSQL connection states, `seq_scan`/`idx_scan`, Redis hits and misses, outbox and consumer lag (no sampler in the sandbox script); statements per request for the before build (it has no counter).
- reading: no difference that the runs can show. Lookup, detail and hot list differ by at most 0.7 ms at P50 and 1 ms at P95/P99 in the medians, in both directions; search's P99 is 29 ms higher after, but its runs spread from 256 to 303 ms before and from 250 to 355 ms after. Every gap is smaller than the spread between runs of the same build (run 3 was faster for both). The micro-benchmark agrees: `go test -bench BenchmarkTracer -benchmem -count 3 ./internal/platform/db/` gives about 4.3 ns per statement outside a request (0 allocations) and 112–115 ns inside one (2 allocations, 96 B), against 1–5 statements of about 1–40 ms each on these routes. One finding for module claim: search spends about 200 ms of its time **in PostgreSQL** (5 statements), so its slow path is a database query, not Elasticsearch.
- limits: at 1 000 QPS (first attempt, same sitting) both builds were overloaded (lookups at the 2 s timeout, about 40 % dropped), so those runs compare nothing and are left out; 200 QPS is the rate both builds pass without errors. Sandbox numbers compare the two builds and say nothing about capacity.

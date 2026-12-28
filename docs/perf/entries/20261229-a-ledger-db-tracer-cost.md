# What the statement tracer of CI-O-007 costs on the S1 read routes (`db_queries`, `db_ms`)
- agent, PR: a-ledger, PR of CI-O-007 (this branch)
- kind: route
- commits: before 828f123 (merge base, no tracer, no new log fields) → after 83e8084 (tracer on the pool, `db_queries` and `db_ms` on every request line)
- machine: sandbox a1, 24 vCPU, 19 GiB, WSL2; the API server and the load driver share these CPUs; PostgreSQL, Redis, Kafka and Elasticsearch are the shared dev middleware on the host (namespace a1), other agents may use them at the same time. Pool: pgx default. Log level info, written to a file, for both builds.
- data: `worker seed-perf` with `perf/config.json`: 2 050 users (50 authors), 500 claims; the worker was not running, so the search index of the namespace has no seeded claims
- command: `BEFORE=828f123 AFTER=83e8084 QPS=200 SECS=60 RUNS=3 server/internal/platform/db/testdata/tracer_cost.sh` (the Go baseline driver of `perf/README.md`, scenario `s1_read`; 5 s unmeasured warm-up per run; before and after alternate, tokens re-signed before each run)
- runs: 3 per build, 200 QPS offered for 60 s, 12 000 requests each, 0 errors, 0 dropped in all six; the table shows the median of the three runs (nearest-rank percentiles of the driver)

| Route (variant) | P50 before | P50 after | P99 before | P99 after | max before (worst run) | max after (worst run) |
|---|---|---|---|---|---|---|
| lookupClaims (all) | 16.0 | 15.4 | 31.3 | 32.1 | 73.4 | 74.6 |
| lookupClaims/hit | 3.9 | 3.6 | 16.1 | 14.9 | 31.1 | 46.4 |
| lookupClaims/miss | 18.6 | 18.1 | 33.2 | 32.1 | 73.4 | 74.6 |
| getHotClaims/guest | 4.1 | 3.9 | 14.6 | 14.2 | 56.8 | 34.7 |
| searchClaims/guest | 213.1 | 210.9 | 299.7 | 328.5 | 334.4 | 404.2 |

(milliseconds; offered = achieved ≈ 199.4–199.7 QPS in every run; error rate 0 % in every run)

Statements per request, from the after build's own request lines (all three runs, `db_queries` / `db_ms`):

| Route | requests | `db_queries` min / median / max | `db_ms` median / P99 |
|---|---|---|---|
| `POST /api/v1/claims/lookup` | 19 669 | 1 / 5 / 11 | 11.9 / 26.5 |
| `GET /api/v1/claims/hot` | 5 758 | 1 / 1 / 9 | 1.3 / 10.3 |
| `GET /api/v1/claims` (search) | 3 859 | 5 / 5 / 12 | 200.6 / 319.9 |
| `GET /api/v1/claims/:claim_id` | 9 714 | 0 / 0 / 14 | 0.0 / 20.9 |

- not collected: server CPU and memory, PostgreSQL connection states, `seq_scan`/`idx_scan`, Redis hits and misses, outbox and consumer lag (no sampler in the sandbox script; the before build has no per-request statement count, so the statements row exists for the after build only).
- reading: no difference that the runs can show. Lookup and hot list differ by at most 0.6 ms at P50 and 1.2 ms at P99, in both directions; search's P99 is 29 ms higher after, but its three runs spread from 256 to 303 ms before and from 250 to 355 ms after. Every gap is smaller than the spread between runs of the same build (run 3 was faster for both). The micro-benchmark agrees: `go test -bench BenchmarkTracer -benchmem -count 3 ./internal/platform/db/` gives 4.2–4.3 ns per statement outside a request (0 allocations) and 107–110 ns inside one (2 allocations, 80 B), against 1–5 statements of about 1–40 ms each on these routes. One finding for module claim: search spends about 200 ms of its time **in PostgreSQL** (5 statements), so its slow path is a database query, not Elasticsearch.
- limits: at 1 000 QPS (first attempt, same sitting) both builds were overloaded (lookups at the 2 s timeout, about 40 % dropped), so those runs compare nothing and are left out; 200 QPS is the rate both builds pass without errors. Sandbox numbers compare the two builds and say nothing about capacity.

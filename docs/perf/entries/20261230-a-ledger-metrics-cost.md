# What the metrics export of CI-O-010 costs on the S1 read routes (`http_requests_total`, `http_request_duration_seconds` on every request)
- agent, PR: a-ledger, the PR of the metrics export (CI-O-010)
- kind: route
- commits: before b4923d32e9d5 → after 62954155690c (the working tree at 6295415: the counter and the histogram in `httpx.AccessLog`, the params cache counter; `YT_METRICS_ADDR` empty, so the collection runs and nothing scrapes, as in production between two scrapes)
- machine: sandbox a1 (24 CPUs, 20 GiB); shared with: the shared dev middleware on the owner's host (namespace a1; other agents may use it at the same time); the server under test, the driver and this tool share the CPUs
- data: the perf seed (2050 users, 500 claims, make perf-seed) plus what earlier runs wrote; mix: lookupClaims/hit ×20, lookupClaims/miss ×30, getClaim/guest ×15, getClaim/user ×10, getHotClaims/guest ×15, searchClaims/guest ×10
- command: make perf-compare BASE=origin/main ROUTES="" QPS=100 SECONDS=30 RUNS=4
- runs: 4 per build, the order alternating by round (before first in odd rounds, after first in even ones), each after clearing this namespace's route caches (yt:a1:claim:*, yt:a1:lookup:*, yt:a1:rl:*; keys cleared before: [2683 2754 2705 2709], after: [2760 2729 2729 2732]) and 5 s of unmeasured warm-up; medians of the runs shown
- measured: 2026-12-30T07:05:23Z

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 24.1 | 2908 | — | — | 0.00 % | - | 5.61 | 16.76 | 19.46 | 32.85 | 5.8 | 71 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 24.5 | 2936 | — | — | 0.00 % | - | 5.55 | 16.13 | 19.41 | 27.11 | 5.7 | 70 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | +0.41 (+2 %) | — | — | — | +0.00 pp | — | -0.07 (-1 %) | -0.64 (-4 %) | -0.05 (-0 %) | -5.74 (-17 %) | — | — |
| getHotClaims | before | — | 15.3 | 1828 | — | — | 0.00 % | - | 3.13 | 4.81 | 6.25 | 10.92 | 1.0 | not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request |
| getHotClaims | after | — | 15.5 | 1819 | — | — | 0.00 % | - | 3.09 | 4.84 | 6.03 | 8.21 | 1.0 | not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request |
| getHotClaims | after − before | — | +0.21 (+1 %) | — | — | — | +0.00 pp | — | -0.04 (-1 %) | +0.03 (+1 %) | -0.22 (-4 %) | -2.71 (-25 %) | — | — |
| lookupClaims | before | — | 50.3 | 6056 | — | — | 0.00 % | - | 7.36 | 11.46 | 14.14 | 21.45 | 4.3 | 62 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 49.5 | 6011 | — | — | 0.00 % | - | 7.32 | 11.24 | 14.43 | 27.94 | 4.3 | 61 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | -0.83 (-2 %) | — | — | — | +0.00 pp | — | -0.04 (-1 %) | -0.23 (-2 %) | +0.29 (+2 %) | +6.49 (+30 %) | — | — |
| searchClaims | before | — | 10.0 | 1208 | — | — | 0.00 % | - | 287 | 312 | 333 | 343 | 5.0 | 99 % (latency_ms truncated to whole ms) |
| searchClaims | after | — | 10.4 | 1234 | — | — | 0.00 % | - | 286 | 311 | 335 | 347 | 5.0 | 99 % (latency_ms truncated to whole ms) |
| searchClaims | after − before | — | +0.37 (+4 %) | — | — | — | +0.00 pp | — | -1.21 (-0 %) | -0.56 (-0 %) | +2.37 (+1 %) | +3.46 (+1 %) | — | — |
| all | before | 100 | 99.2 | 12000 | 30.2 | 0 | 0.00 % | - | 6.92 | 287 | 305 | 343 | 4.2 | 91 % (latency_ms truncated to whole ms) |
| all | after | 100 | 99.5 | 12000 | 30.2 | 0 | 0.00 % | - | 6.90 | 286 | 300 | 347 | 4.2 | 92 % (latency_ms truncated to whole ms) |
| all | after − before | — | +0.26 (+0 %) | — | — | — | +0.00 pp | — | -0.02 (-0 %) | -1.05 (-0 %) | -5.16 (-2 %) | +3.46 (+1 %) | — | — |

P50…max and achieved QPS are the median of the runs; requests, dropped requests and errors the sum over the runs; measured seconds the median (asked: 30 s per run). The request log's latency_ms is truncated to whole ms.

| resource (median of the runs) | before | after |
|---|---|---|
| server CPU, cores (CPU s per measured s) | 0.12 | 0.12 |
| server memory, MiB (max RSS) | 38 | 39 |
| PostgreSQL connections active (max of 1 s samples) | 5 | 5 |
| … idle in a transaction (max) | 2 | 1 |
| … waiting on a lock (max) | 0 | 0 |
| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM User a1 has no permissions to run the 'info' command | not collected: NOPERM User a1 has no permissions to run the 'info' command |
| Redis keyspace_misses (difference; the whole shared Redis) | not collected: NOPERM User a1 has no permissions to run the 'info' command | not collected: NOPERM User a1 has no permissions to run the 'info' command |
| outbox rows pending at the end (at the start) | 252 (252) | 252 (252) |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 102 / 51192, claim_sources 0 / 26829, evidences 0 / 5549, votes 0 / 4669, comments 0 / 3416, users 0 / 2538, favourites 0 / 1253, config_params 38 / 0
- after: claims 150 / 50087, claim_sources 0 / 26272, evidences 0 / 5247, votes 0 / 4458, comments 0 / 3252, users 0 / 2466, favourites 0 / 1206, config_params 32 / 0

- not collected: Redis keyspace_hits, keyspace_misses: NOPERM User a1 has no permissions to run the 'info' command; consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49); GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49); statement statistics: pg_stat_statements is not installed
- reading: no measurable cost. Every after − before gap is inside the same-commit control taken in the same sitting (below): `all` P50 −0.3 % against the control's −0.6 %, P95 −0.4 % against −0.3 %, P99 −1.7 % against +0.8 %; by route the P50 gaps are 1 % or less in both, and the P99 and max gaps of single routes (up to ±30 % for max) are of the same size in the control. Server CPU (0.12 cores) and RSS (38 → 39 MiB; the control 39 → 40) do not move. What the middleware adds per request is one map lookup, two atomic adds and a histogram bucket search, against 3–300 ms a request on these routes.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

## Control: the same commit on both sides (`make perf-compare BASE=HEAD RUNS=4 QPS=100 SECONDS=30`, same sitting, measured just before)

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 24.5 | 2929 | — | — | 0.00 % | - | 5.41 | 16.05 | 18.79 | 24.55 | 5.6 | 70 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 24.8 | 3018 | — | — | 0.00 % | - | 5.30 | 16.24 | 20.73 | 29.27 | 5.7 | 70 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | +0.33 (+1 %) | — | — | — | +0.00 pp | — | -0.11 (-2 %) | +0.19 (+1 %) | +1.94 (+10 %) | +4.72 (+19 %) | — | — |
| getHotClaims | before | — | 15.6 | 1841 | — | — | 0.00 % | - | 3.12 | 4.67 | 5.78 | 7.94 | 1.0 | not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request |
| getHotClaims | after | — | 15.0 | 1836 | — | — | 0.00 % | - | 3.06 | 4.74 | 6.04 | 11.55 | 1.0 | not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request |
| getHotClaims | after − before | — | -0.53 (-3 %) | — | — | — | +0.00 pp | — | -0.06 (-2 %) | +0.08 (+2 %) | +0.27 (+5 %) | +3.61 (+45 %) | — | — |
| lookupClaims | before | — | 50.2 | 6063 | — | — | 0.00 % | - | 7.25 | 11.19 | 13.53 | 21.28 | 4.3 | 62 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 49.1 | 5910 | — | — | 0.00 % | - | 7.26 | 11.37 | 13.45 | 20.01 | 4.3 | 61 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | -1.15 (-2 %) | — | — | — | +0.00 pp | — | +0.01 (+0 %) | +0.17 (+2 %) | -0.08 (-1 %) | -1.27 (-6 %) | — | — |
| searchClaims | before | — | 9.7 | 1167 | — | — | 0.00 % | - | 287 | 313 | 332 | 355 | 5.0 | 100 % (latency_ms truncated to whole ms) |
| searchClaims | after | — | 10.3 | 1236 | — | — | 0.00 % | - | 286 | 316 | 337 | 341 | 5.0 | 100 % (latency_ms truncated to whole ms) |
| searchClaims | after − before | — | +0.63 (+6 %) | — | — | — | +0.00 pp | — | -1.46 (-1 %) | +2.14 (+1 %) | +5.06 (+2 %) | -14.01 (-4 %) | — | — |
| all | before | 100 | 99.4 | 12000 | 30.2 | 0 | 0.00 % | - | 6.83 | 287 | 303 | 355 | 4.2 | 92 % (latency_ms truncated to whole ms) |
| all | after | 100 | 99.5 | 12000 | 30.2 | 0 | 0.00 % | - | 6.79 | 286 | 306 | 341 | 4.2 | 92 % (latency_ms truncated to whole ms) |
| all | after − before | — | +0.05 (+0 %) | — | — | — | +0.00 pp | — | -0.04 (-1 %) | -1.00 (-0 %) | +2.50 (+1 %) | -14.01 (-4 %) | — | — |

P50…max and achieved QPS are the median of the runs; requests, dropped requests and errors the sum over the runs; measured seconds the median (asked: 30 s per run). The request log's latency_ms is truncated to whole ms.

| resource (median of the runs) | before | after |
|---|---|---|
| server CPU, cores (CPU s per measured s) | 0.12 | 0.12 |
| server memory, MiB (max RSS) | 39 | 40 |
| PostgreSQL connections active (max of 1 s samples) | 6 | 4 |
| … idle in a transaction (max) | 1 | 1 |
| … waiting on a lock (max) | 0 | 0 |
| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM User a1 has no permissions to run the 'info' command | not collected: NOPERM User a1 has no permissions to run the 'info' command |
| Redis keyspace_misses (difference; the whole shared Redis) | not collected: NOPERM User a1 has no permissions to run the 'info' command | not collected: NOPERM User a1 has no permissions to run the 'info' command |
| outbox rows pending at the end (at the start) | 252 (252) | 252 (252) |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 104 / 50901, claim_sources 0 / 26919, evidences 0 / 5301, votes 0 / 4453, comments 0 / 3267, users 0 / 2421, favourites 0 / 1188, config_params 33 / 0
- after: claims 114 / 51328, claim_sources 0 / 26324, evidences 0 / 5476, votes 0 / 4654, comments 0 / 3386, users 0 / 2563, favourites 0 / 1268, config_params 32 / 0

- not collected: Redis keyspace_hits, keyspace_misses: NOPERM User a1 has no permissions to run the 'info' command; consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49); GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49); statement statistics: pg_stat_statements is not installed

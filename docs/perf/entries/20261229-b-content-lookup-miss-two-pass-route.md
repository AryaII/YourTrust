# Lookup miss under `make perf-compare` at 100 000 claims (the large seed): the similar step in two passes, with an A/A control
- agent, PR: b-content, #244
- kind: route
- commits: before b2a824992598 → after 538ad3a010f6
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents; the server under test, the driver and this tool share the CPUs
- data: the perf seed (2050 users, 100500 claims, make perf-seed) plus what earlier runs wrote; mix: lookupClaims/hit ×20, lookupClaims/miss ×30, getClaim/guest ×15, getClaim/user ×10, getHotClaims/guest ×15, searchClaims/guest ×10
- command: YT_ENV=dev make perf-compare BASE=b2a8249 QPS=200 SECONDS=30 RUNS=3 (the s1_read mix, as a3's run of perf/README.md "What 100 000 claims show"); the A/A control: the same with BASE=HEAD on a clean tree at 538ad3a
- runs: 3 per build, alternating before and after, each after 5 s of unmeasured warm-up; medians of the runs shown
- measured: 2026-12-29T15:21:02Z (the change) and the A/A control right after it
### The change (before = b2a8249, after = 538ad3a)


| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 50.7 | 4563 | — | — | 0.00 % | - | 30.33 | 83.30 | 165 | 270 | 12.0 | 57 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 50.6 | 4563 | — | — | 0.00 % | - | 19.80 | 29.98 | 43.38 | 88.93 | 11.9 | 80 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | -0.10 (-0 %) | — | — | — | +0.00 pp | — | -10.53 (-35 %) | -53.32 (-64 %) | -121.60 (-74 %) | -180.64 (-67 %) | — | — |
| getHotClaims | before | — | 29.6 | 2671 | — | — | 0.00 % | - | 7.84 | 44.40 | 75.06 | 150 | 1.2 | 21 % (latency_ms truncated to whole ms) |
| getHotClaims | after | — | 30.7 | 2729 | — | — | 0.00 % | - | 4.85 | 13.07 | 16.46 | 33.96 | 1.3 | 41 % (latency_ms truncated to whole ms) |
| getHotClaims | after − before | — | +1.08 (+4 %) | — | — | — | +0.00 pp | — | -2.99 (-38 %) | -31.34 (-71 %) | -58.60 (-78 %) | -116.32 (-77 %) | — | — |
| lookupClaims | before | — | 99.0 | 8985 | — | — | 0.00 % | - | 197 | 405 | 457 | 588 | 6.8 | 86 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 99.1 | 8963 | — | — | 0.00 % | - | 103 | 153 | 169 | 209 | 6.6 | 95 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | +0.12 (+0 %) | — | — | — | +0.00 pp | — | -93.32 (-47 %) | -252.04 (-62 %) | -287.48 (-63 %) | -379.01 (-65 %) | — | — |
| searchClaims | before | — | 19.8 | 1781 | — | — | 0.00 % | - | 14.20 | 44.42 | 93.14 | 152 | 1.3 | 17 % (latency_ms truncated to whole ms) |
| searchClaims | after | — | 19.4 | 1745 | — | — | 0.00 % | - | 8.22 | 18.09 | 21.43 | 29.06 | 1.7 | 29 % (latency_ms truncated to whole ms) |
| searchClaims | after − before | — | -0.38 (-2 %) | — | — | — | +0.00 pp | — | -5.97 (-42 %) | -26.33 (-59 %) | -71.71 (-77 %) | -122.72 (-81 %) | — | — |
| all | before | 200 | 198.6 | 18000 | 30.2 | 0 | 0.00 % | - | 31.79 | 364 | 437 | 588 | 6.7 | 80 % (latency_ms truncated to whole ms) |
| all | after | 200 | 199.4 | 18000 | 30.1 | 0 | 0.00 % | - | 18.62 | 142 | 162 | 209 | 6.7 | 91 % (latency_ms truncated to whole ms) |
| all | after − before | — | +0.82 (+0 %) | — | — | — | +0.00 pp | — | -13.17 (-41 %) | -221.45 (-61 %) | -275.25 (-63 %) | -379.01 (-65 %) | — | — |

P50…max and achieved QPS are the median of the runs; requests, dropped requests and errors the sum over the runs; measured seconds the median (asked: 30 s per run). The request log's latency_ms is truncated to whole ms.

| resource (median of the runs) | before | after |
|---|---|---|
| server CPU, cores (CPU s per measured s) | 0.42 | 0.44 |
| server memory, MiB (max RSS) | 49 | 45 |
| PostgreSQL connections active (max of 1 s samples) | 22 | 13 |
| … idle in a transaction (max) | 8 | 3 |
| … waiting on a lock (max) | 0 | 0 |
| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM User a2 has no permissions to run the 'info' command | not collected: NOPERM User a2 has no permissions to run the 'info' command |
| Redis keyspace_misses (difference; the whole shared Redis) | not collected: NOPERM User a2 has no permissions to run the 'info' command | not collected: NOPERM User a2 has no permissions to run the 'info' command |
| outbox rows pending at the end (at the start) | 1105 (1105) | 1105 (1105) |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 0 / 108606, evidences 0 / 27357, claim_sources 0 / 20499, votes 0 / 17881, comments 0 / 15966, users 0 / 6487, favourites 0 / 1913, config_params 39 / 0
- after: claims 0 / 109504, evidences 0 / 28448, votes 0 / 18433, comments 0 / 16503, claim_sources 0 / 15866, users 0 / 6491, favourites 0 / 1931, config_params 24 / 0

### A/A control (before and after both 538ad3a: the order bias of this setup)

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 49.4 | 4446 | — | — | 0.00 % | - | 20.51 | 33.57 | 47.97 | 76.18 | 12.0 | 80 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 48.9 | 4460 | — | — | 0.00 % | - | 20.45 | 29.99 | 34.02 | 54.74 | 11.9 | 80 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | -0.56 (-1 %) | — | — | — | +0.00 pp | — | -0.06 (-0 %) | -3.58 (-11 %) | -13.95 (-29 %) | -21.44 (-28 %) | — | — |
| getHotClaims | before | — | 29.7 | 2717 | — | — | 0.00 % | - | 4.95 | 13.69 | 20.20 | 37.83 | 1.2 | 39 % (latency_ms truncated to whole ms) |
| getHotClaims | after | — | 29.1 | 2652 | — | — | 0.00 % | - | 4.96 | 14.28 | 17.97 | 21.77 | 1.5 | 43 % (latency_ms truncated to whole ms) |
| getHotClaims | after − before | — | -0.58 (-2 %) | — | — | — | +0.00 pp | — | +0.01 (+0 %) | +0.60 (+4 %) | -2.22 (-11 %) | -16.06 (-42 %) | — | — |
| lookupClaims | before | — | 99.9 | 9038 | — | — | 0.00 % | - | 105 | 164 | 182 | 233 | 7.2 | 93 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 101.0 | 9103 | — | — | 0.00 % | - | 106 | 145 | 158 | 199 | 6.4 | 95 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | +1.11 (+1 %) | — | — | — | +0.00 pp | — | +1.30 (+1 %) | -18.95 (-12 %) | -23.38 (-13 %) | -34.13 (-15 %) | — | — |
| searchClaims | before | — | 19.5 | 1799 | — | — | 0.00 % | - | 8.46 | 19.06 | 24.39 | 57.78 | 1.5 | 27 % (latency_ms truncated to whole ms) |
| searchClaims | after | — | 18.9 | 1785 | — | — | 0.00 % | - | 8.51 | 19.26 | 22.33 | 25.29 | 1.8 | 28 % (latency_ms truncated to whole ms) |
| searchClaims | after − before | — | -0.53 (-3 %) | — | — | — | +0.00 pp | — | +0.05 (+1 %) | +0.20 (+1 %) | -2.06 (-8 %) | -32.49 (-56 %) | — | — |
| all | before | 200 | 199.3 | 18000 | 30.1 | 0 | 0.00 % | - | 19.75 | 152 | 175 | 233 | 6.9 | 90 % (latency_ms truncated to whole ms) |
| all | after | 200 | 199.4 | 18000 | 30.1 | 0 | 0.00 % | - | 19.30 | 138 | 151 | 199 | 6.6 | 91 % (latency_ms truncated to whole ms) |
| all | after − before | — | +0.06 (+0 %) | — | — | — | +0.00 pp | — | -0.46 (-2 %) | -14.16 (-9 %) | -23.73 (-14 %) | -34.13 (-15 %) | — | — |

- not collected: Redis keyspace_hits, keyspace_misses: NOPERM User a2 has no permissions to run the 'info' command; consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49); GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49); statement statistics: pg_stat_statements is not installed
- reading: `lookupClaims` (the hit and the miss together, 30 of the mix's 100 are misses) P50 197 → 103 ms, **P99 457 → 169 ms**, max 588 → 209 ms; the A/A control moves the same route by −13 % at P99 (182 → 158 ms, the second build gains from warm caches), so the change is about −60 % net of the bias, and P99 is under the 200 ms target in both runs of the new code (169 and 158 ms). The other routes get faster too in the change run (getClaim P99 165 → 43 ms) because the misses no longer hold the database's CPU; in the A/A control they move by at most 29 %. The large seed's titles have 400 topics, so a miss matches about 250 claims of the same sentence: the first pass is enough. 0 errors, 0 sequential scans of `claims` in both builds.
- not shown: the route at 200 QPS of misses alone (`ROUTES=lookupClaims/miss`) saturates this sandbox in both builds (2 s timeouts, 503 on 89 % of requests before and 11 % after): that is the capacity of the sandbox, not a latency, and it is left out of the table.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

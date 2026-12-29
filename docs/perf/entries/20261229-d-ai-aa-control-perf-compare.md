# perf-compare same-commit control after CI-B-029 (2): caches cleared before every run, order alternating
- agent, PR: d-ai, #NNN
- kind: route
- commits: before c0dcf0bc2191 → after c0dcf0bc2191 + uncommitted changes
- machine: sandbox a3 (24 CPUs, 20 GiB); shared with: the other agents' namespaces on the owner's host (PostgreSQL, Redis, Elasticsearch remote); the server under test, the driver and this tool share the CPUs
- data: the perf seed (2050 users, 500 claims, make perf-seed) plus what earlier runs wrote; mix: lookupClaims/hit ×20, lookupClaims/miss ×30, getClaim/guest ×15, getClaim/user ×10, getHotClaims/guest ×15, searchClaims/guest ×10
- command: make perf-compare BASE=HEAD ROUTES="" QPS=100 SECONDS=30 RUNS=4
- runs: 4 per build, the order alternating by round (before first in odd rounds, after first in even ones), each after clearing this namespace's route caches (yt:a3:claim:*, yt:a3:lookup:*, yt:a3:rl:*; keys cleared before: [1106 2625 2595 2631], after: [2655 2613 2653 2591]) and 5 s of unmeasured warm-up; medians of the runs shown
- measured: 2026-12-29T15:23:53Z

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 25.4 | 3014 | — | — | 0.00 % | - | 8.59 | 27.17 | 38.83 | 68.33 | 5.6 | 71 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 25.3 | 3010 | — | — | 0.00 % | - | 9.14 | 34.64 | 52.24 | 70.98 | 5.6 | 71 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | -0.17 (-1 %) | — | — | — | +0.00 pp | — | +0.55 (+6 %) | +7.47 (+28 %) | +13.41 (+35 %) | +2.65 (+4 %) | — | — |
| getHotClaims | before | — | 15.0 | 1826 | — | — | 0.00 % | - | 4.79 | 7.61 | 11.35 | 27.94 | 1.0 | not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request |
| getHotClaims | after | — | 14.9 | 1799 | — | — | 0.00 % | - | 5.04 | 10.07 | 15.02 | 22.17 | 1.0 | 36 % (latency_ms truncated to whole ms) |
| getHotClaims | after − before | — | -0.08 (-1 %) | — | — | — | +0.00 pp | — | +0.25 (+5 %) | +2.46 (+32 %) | +3.67 (+32 %) | -5.77 (-21 %) | — | — |
| lookupClaims | before | — | 49.7 | 5957 | — | — | 0.00 % | - | 11.38 | 18.04 | 25.49 | 60.99 | 4.1 | 61 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 50.4 | 6048 | — | — | 0.00 % | - | 11.87 | 22.27 | 32.88 | 50.07 | 4.1 | 61 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | +0.70 (+1 %) | — | — | — | +0.00 pp | — | +0.49 (+4 %) | +4.23 (+23 %) | +7.39 (+29 %) | -10.93 (-18 %) | — | — |
| searchClaims | before | — | 10.0 | 1203 | — | — | 0.00 % | - | 7.00 | 9.70 | 14.09 | 23.70 | 1.0 | 26 % (latency_ms truncated to whole ms) |
| searchClaims | after | — | 9.5 | 1143 | — | — | 0.00 % | - | 7.11 | 14.36 | 19.29 | 24.83 | 1.0 | 25 % (latency_ms truncated to whole ms) |
| searchClaims | after − before | — | -0.47 (-5 %) | — | — | — | +0.00 pp | — | +0.11 (+2 %) | +4.67 (+48 %) | +5.19 (+37 %) | +1.13 (+5 %) | — | — |
| all | before | 100 | 100.0 | 12000 | 30.0 | 0 | 0.00 % | - | 8.03 | 20.87 | 29.27 | 78.10 | 3.7 | 59 % (latency_ms truncated to whole ms) |
| all | after | 100 | 100.0 | 12000 | 30.0 | 0 | 0.00 % | - | 8.72 | 25.23 | 40.18 | 70.98 | 3.7 | 60 % (latency_ms truncated to whole ms) |
| all | after − before | — | -0.03 (-0 %) | — | — | — | +0.00 pp | — | +0.68 (+9 %) | +4.36 (+21 %) | +10.91 (+37 %) | -7.12 (-9 %) | — | — |

P50…max and achieved QPS are the median of the runs; requests, dropped requests and errors the sum over the runs; measured seconds the median (asked: 30 s per run). The request log's latency_ms is truncated to whole ms.

| resource (median of the runs) | before | after |
|---|---|---|
| server CPU, cores (CPU s per measured s) | 0.19 | 0.19 |
| server memory, MiB (max RSS) | 37 | 37 |
| PostgreSQL connections active (max of 1 s samples) | 1 | 1 |
| … idle in a transaction (max) | 1 | 2 |
| … waiting on a lock (max) | 0 | 0 |
| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM User a3 has no permissions to run the 'info' command | not collected: NOPERM User a3 has no permissions to run the 'info' command |
| Redis keyspace_misses (difference; the whole shared Redis) | not collected: NOPERM User a3 has no permissions to run the 'info' command | not collected: NOPERM User a3 has no permissions to run the 'info' command |
| outbox rows pending at the end (at the start) | 800 (800) | 800 (800) |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 0 / 70379, claim_sources 11 / 6694, evidences 4708 / 0, votes 10 / 4199, comments 0 / 3142, users 0 / 2471, favourites 0 / 1222, config_params 52 / 0
- after: claims 0 / 68683, claim_sources 6 / 6734, evidences 4807 / 0, votes 2 / 4263, comments 0 / 3083, users 0 / 2475, favourites 0 / 1208, config_params 39 / 0

- not collected: Redis keyspace_hits, keyspace_misses: NOPERM User a3 has no permissions to run the 'info' command; consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49); GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49); statement statistics: pg_stat_statements is not installed
- reading: a same-commit control after CI-B-029 (2) (caches cleared before every run, order alternating). The difference is noise: +9 % at P50 here, −13 % in the RUNS=3 control just before, against a constant −21 % for the second build before the change. Per run the second build of a round was faster in 3 of 4 rounds, but by 0.3–1.9 ms, not a fifth (round 1: 9.36 → 12.12 ms; rounds 2–4: −1.9, −0.3, −0.7 ms). Noise floor in this sandbox at 100 QPS for 30 s: about ±10 % at P50, ±40 % at P99.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

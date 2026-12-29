# Lookup miss and logged-in claim detail under `make perf-compare` (CI-D-017 (4)), with an A/A control
- agent, PR: b-content, #NNN
- kind: route
- commits: before 59a51e9312db (origin/main) → after bb95632 (`SimilarClaims` without the join back to claims)
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents; the server under test, the driver and this tool share the CPUs
- data: the perf seed in namespace a2 (2 050 users, 500 claims, `worker seed-perf` against a sandbox API server) plus 65 300 claims, 14 209 evidence items and 1 031 418 comments left by earlier tests; mix: getClaim/user ×10, lookupClaims/miss ×30
- command: YT_ENV=dev make perf-compare BASE=origin/main ROUTES=getClaim/user,lookupClaims/miss QPS=100 SECONDS=30 RUNS=3 (the A/A control: the same command with the working tree at origin/main)
- runs: 3 per build, alternating before and after, each after 5 s of unmeasured warm-up; medians of the runs shown
- measured: 2026-12-29T12:49:07Z (the change) and 12:53:29Z (the A/A control)

### The change (before = origin/main, after = bb95632)

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 24.7 | 2220 | — | — | 0.00 % | - | 5.46 | 16.22 | 18.15 | 21.62 | 6.8 | 69 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 25.3 | 2265 | — | — | 0.00 % | - | 5.38 | 15.63 | 18.15 | 27.16 | 5.1 | 64 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | +0.64 (+3 %) | — | — | — | +0.00 pp | — | -0.08 (-1 %) | -0.60 (-4 %) | +0.01 (+0 %) | +5.53 (+26 %) | — | — |
| lookupClaims | before | — | 75.3 | 6780 | — | — | 0.00 % | - | 12.13 | 14.06 | 16.79 | 25.05 | 5.1 | 81 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 74.7 | 6735 | — | — | 0.00 % | - | 6.36 | 11.69 | 13.46 | 19.80 | 4.3 | 77 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | -0.63 (-1 %) | — | — | — | +0.00 pp | — | -5.77 (-48 %) | -2.37 (-17 %) | -3.33 (-20 %) | -5.25 (-21 %) | — | — |
| all | before | 100 | 100.0 | 9000 | 30.0 | 0 | 0.00 % | - | 12.04 | 15.02 | 17.75 | 25.05 | 5.5 | 79 % (latency_ms truncated to whole ms) |
| all | after | 100 | 100.0 | 9000 | 30.0 | 0 | 0.00 % | - | 6.25 | 13.82 | 16.71 | 27.16 | 4.5 | 74 % (latency_ms truncated to whole ms) |
| all | after − before | — | +0.02 (+0 %) | — | — | — | +0.00 pp | — | -5.80 (-48 %) | -1.20 (-8 %) | -1.04 (-6 %) | +2.11 (+8 %) | — | — |

| resource (median of the runs) | before | after |
|---|---|---|
| server CPU, cores (CPU s per measured s) | 0.14 | 0.13 |
| server memory, MiB (max RSS) | 36 | 35 |
| PostgreSQL connections active (max of 1 s samples) | 1 | 0 |
| … idle in a transaction (max) | 1 | 0 |
| … waiting on a lock (max) | 0 | 0 |
| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM User a2 has no permissions to run the 'info' command | not collected: NOPERM User a2 has no permissions to run the 'info' command |
| Redis keyspace_misses (difference; the whole shared Redis) | not collected: NOPERM User a2 has no permissions to run the 'info' command | not collected: NOPERM User a2 has no permissions to run the 'info' command |
| outbox rows pending at the end (at the start) | 3349 (3349) | 3349 (3349) |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 6964 / 35518, claim_sources 0 / 35611, votes 0 / 4038, users 0 / 3108, evidences 0 / 2678, favourites 0 / 2294, comments 0 / 1744, config_params 26 / 0
- after: claims 0 / 7475, votes 0 / 3601, users 0 / 2750, favourites 0 / 2316, evidences 0 / 2134, comments 0 / 1285, claim_sources 0 / 1053, config_params 15 / 0

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 6964 / 35518, claim_sources 0 / 35611, votes 0 / 4038, users 0 / 3108, evidences 0 / 2678, favourites 0 / 2294, comments 0 / 1744, config_params 26 / 0
- after: claims 0 / 7475, votes 0 / 3601, users 0 / 2750, favourites 0 / 2316, evidences 0 / 2134, comments 0 / 1285, claim_sources 0 / 1053, config_params 15 / 0

### A/A control (before and after both origin/main, minutes later)

| route | build | offered QPS | achieved QPS | requests | measured s | dropped | error rate | errors by status | P50 ms | P95 ms | P99 ms | max ms | db_queries / request | db_ms share of latency |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| getClaim | before | — | 24.7 | 2235 | — | — | 0.00 % | - | 7.71 | 21.74 | 27.03 | 39.56 | 6.9 | 68 % (latency_ms truncated to whole ms) |
| getClaim | after | — | 24.6 | 2208 | — | — | 0.00 % | - | 5.31 | 15.96 | 19.35 | 27.20 | 5.2 | 64 % (latency_ms truncated to whole ms) |
| getClaim | after − before | — | -0.13 (-1 %) | — | — | — | +0.00 pp | — | -2.40 (-31 %) | -5.78 (-27 %) | -7.68 (-28 %) | -12.36 (-31 %) | — | — |
| lookupClaims | before | — | 75.3 | 6765 | — | — | 0.00 % | - | 13.46 | 18.45 | 22.72 | 38.51 | 5.1 | 79 % (latency_ms truncated to whole ms) |
| lookupClaims | after | — | 75.4 | 6792 | — | — | 0.00 % | - | 10.61 | 15.54 | 18.47 | 27.52 | 4.3 | 85 % (latency_ms truncated to whole ms) |
| lookupClaims | after − before | — | +0.14 (+0 %) | — | — | — | +0.00 pp | — | -2.85 (-21 %) | -2.91 (-16 %) | -4.25 (-19 %) | -10.99 (-29 %) | — | — |
| all | before | 100 | 100.0 | 9000 | 30.0 | 0 | 0.00 % | - | 13.36 | 19.63 | 24.22 | 39.56 | 5.5 | 77 % (latency_ms truncated to whole ms) |
| all | after | 100 | 100.0 | 9000 | 30.0 | 0 | 0.00 % | - | 10.33 | 16.05 | 18.50 | 39.68 | 4.5 | 82 % (latency_ms truncated to whole ms) |
| all | after − before | — | -0.00 (-0 %) | — | — | — | +0.00 pp | — | -3.03 (-23 %) | -3.58 (-18 %) | -5.72 (-24 %) | +0.12 (+0 %) | — | — |

seq_scan / idx_scan over the run (summed over the runs; tables with a change):

- before: claims 6971 / 35590, claim_sources 0 / 35706, votes 0 / 4081, users 0 / 3118, evidences 0 / 2737, favourites 0 / 2303, comments 0 / 1778, config_params 20 / 0
- after: claims 6995 / 7829, votes 0 / 3589, users 0 / 2722, favourites 0 / 2272, evidences 0 / 2184, claim_sources 0 / 1343, comments 0 / 1317, config_params 15 / 0

- not collected: Redis keyspace_hits, keyspace_misses: NOPERM User a2 has no permissions to run the 'info' command; consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49); GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49); statement statistics: pg_stat_statements is not installed
- reading: the sequential scans of `claims` go from 6 964 to 0 over the three runs (about one per lookup miss; the control keeps 6 971 → 6 995), so the cause a3 guessed is confirmed and removed. The latencies need the control: with the same build on both sides "after" is already 21 % faster at P50 and 19 % at P99 for the lookup, and sends fewer statements (5.1 → 4.3 per lookup), because the claim-page and count caches (60 s, `pageTTL`) that "before" filled are still warm when "after" runs. Net of that, the lookup miss gains about a quarter at P50 (−48 % against −21 %) and nothing measurable at P99 (−20 % against −19 %) at 100 QPS; the gain that matters is under load, where the misses (30 % of S1) no longer each read the whole table. The logged-in claim detail sends no sequential scan of `evidences` here (0 in both runs): the table a3 measured on was nearly empty, see `20261229-b-content-evidences-seq-scans.md`.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). The "after" side of perf-compare is favoured by caches that "before" warmed (the control above); the owner's k6 run decides NFR-PERF.

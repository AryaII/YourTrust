# NFR-PERF baseline: the three k6 scenarios on the owner's host (the first of three formal runs, CI-O-009)
- agent, PR: owner, the contract PR that adds this file
- kind: full run
- commits: `59a51e9` (main after #233). No before and after: this is the baseline; the retest will be compared with it
- machine: the owner's host (WSL2; 24 vCPU as the agents' containers on the same machine report; memory not recorded). The whole stack in compose with one `server` instance; k6 0.55.0 in a container on the compose network, calling `http://server:8080` directly (not through Nginx). k6 and the server share the CPUs. The four agents were idle
- data: `make perf-seed` on the owner's stack database: 2 050 users (50 authors), 500 claims, 3 likes each, made through the real API; 60 s wait before the first scenario. Migration version 19
- command: `make perf-seed`, `sleep 60`, `make perf PROFILE=smoke` (every threshold passed), then `make perf` (`perf/README.md`)
- runs: one full run per scenario; the numbers are k6's own summary as the owner pasted it

S1 read (750 s: 120 s up to 2 000 QPS, 600 s at 2 000 QPS, 30 s down; 1 800 requests/s offered on average with the ramps; 1 349 999 requests, 0 errors, 0 dropped iterations):

| Route | requests | achieved/s | errors | P50 ms | P95 ms | P99 ms | max ms | target P99 ms |
|---|---|---|---|---|---|---|---|---|
| lookupClaims | 675 080 | 900.1 | 0 | 2.2 | 4.0 | 5.0 | 36.2 | 200 |
| getClaim | 336 464 | 448.6 | 0 | 0.5 | 1.5 | 2.6 | 41.0 | 200 |
| getHotClaims | 203 163 | 270.9 | 0 | 0.9 | 1.6 | 2.2 | 22.4 | 200 |
| searchClaims | 135 292 | 180.4 | 0 | 2.3 | 3.4 | 4.6 | 46.7 | 200 |

S2 write (375 s: 60 s up to 200 QPS, 300 s at 200 QPS, 15 s down; 180 requests/s offered on average; 67 499 requests, 0 errors, 0 dropped iterations; `report_write_within_300ms` 100.00 %):

| Route | requests | achieved/s | errors | P50 ms | P95 ms | P99 ms | max ms | target P99 ms |
|---|---|---|---|---|---|---|---|---|
| castVote | 60 668 | 161.8 | 0 | 2.7 | 4.0 | 39.0 | 154.4 | 500 |
| createComment | 6 831 | 18.2 | 0 | 2.8 | 4.0 | 35.4 | 156.8 | 500 |

S3 hot vote (1 000 different users vote on one claim at the same moment, once each; 35.2 s with the preparation; 0 errors; `report_write_within_300ms` 100.00 %):

| Route | requests | errors | P50 ms | P95 ms | P99 ms | max ms | target |
|---|---|---|---|---|---|---|---|
| castVote | 1 000 | 0 | 116.5 | 189.1 | 195.5 | 197.3 | P99 500 ms, no error |
| getClaim (each voter's read before the vote, spread over the start; no threshold) | 1 000 | 0 | 28.4 | 92.5 | 97.4 | 154.2 | none |

The smoke run of S3 before it (50 voters): castVote P50 14.5 ms, P99 17.0 ms, 0 errors.

- not collected: server CPU and memory, PostgreSQL connection states, `seq_scan`/`idx_scan`, statements per request, Redis hits and misses (the cache hit rate), outbox and consumer lag. No sampler ran beside k6; `pg_stat_statements` is not enabled (row 49 of `docs/deferred.md`). The summaries of the smoke run of S1 and S2 were not kept.
- reading: every threshold of the three scenarios passed with a wide margin. The slow routes of a3's sandbox baseline of 2026-12-27 (lookup miss P99 272 ms and the detail of a logged-in user 263 ms at 2 000 QPS) do not appear here; a3 read them then as round trips to the remote middleware, and on the host the middleware is on the same compose network. That agrees, but was not verified on its own. In S3 the P50 rises from 14.5 ms (50 voters) to 116.5 ms (1 000 voters): the votes queue; where they queue was not looked at. The `achieved/s` of S3 is not a throughput (the run is mostly preparation).
- limits: (1) 500 claims: every table fits in memory and most reads are probably served from the cache, so a sequential scan costs nothing here; (2) the cache hit rate, the third pass line of S1 in architecture 13.3 (above 90 %), has no evidence; (3) S3 checks that every vote answers 200, not the counts afterwards; (4) the load generator and one server instance share one machine. For these reasons this run does not state capacity and NFR-PERF stays `passes: false` until the retest (CI-O-009).

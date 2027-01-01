# The lookup miss can no longer fill the pool: a gate of 4 similar queries per process and a 60 s cache of the similar answer (S1 rerun 2027-01-01)
- agent, PR: b-content, #NNN
- kind: route
- commits: before 0ae159e (main; exported with `git archive origin/main server db` to /tmp, the same test file copied in) → after 1cb8e33 (measured on the working tree just before that commit; the gate and the cache were as committed, and the later review fixes change only the flight group's panic and cancellation handling)
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents (PostgreSQL and Redis on the owner's host); the server under test and the load generator are one test process
- data: claims 174 488 rows: 100 000 inserted and committed by the test in the exact title shape of the large perf seed (400 topics), 2 000 of them bound to a URL, plus 74 488 already in the namespace; deleted at the end of every run
- command: YT_PERF_LOOKUP_LOAD=1 YT_PERF_LOOKUP_SECONDS=30 go test -tags integration -count=1 -run TestNfrPerf_LookupMissLoad_Integration -v ./cmd/api/ (in `server/`; the test is `server/cmd/api/lookup_load_integration_test.go`)
- runs: one run of 30 s per build (one sitting; before, after, after with 8 places, in that order), after a 20 s run of each for a first look (same picture); the production wiring (`newEngine`), a pool of 24 as the owner's server, open loop, each request with a 2 s deadline, at most 400 in flight per route (beyond that an iteration is dropped, as k6 drops it); the namespace's route caches (`yt:<ns>:lookup:*`, `yt:<ns>:claim:*`) cleared before each run
- measured: 2027-01-01T13:40Z to 14:00Z

### SimilarClaims alone (claim.LookupReader.Similar, one chunk, closed loop), the same statement in both builds

| callers | done per second | P50 | P99 |
|---|---|---|---|
| 1 | 10.7 | 92 ms | 104 ms |
| 24 (a pool of 24) | 148.5 | 160 ms | 198 ms |

### The route mix: lookup misses 600/s (S1's rate), lookup hits 200/s, getClaim as a guest 300/s, 30 s

| route | field | before (0ae159e) | after (gate 4 + cache) | after, gate 8 (not chosen) |
|---|---|---|---|---|
| lookupClaims/miss | answered / dropped | 6 135 / 11 647 | 17 986 / 0 | 17 991 / 0 |
|  | 200 / 503 | 170 / 5 965 | 14 195 / 3 791 | 15 758 / 2 233 |
|  | second half of the run: 200 / 503 | 0 / 2 903 | 9 001 / 0 | 8 995 / 0 |
|  | P50 / P99 | 2 000 / 2 002 ms | 7.1 / 137.5 ms | 7.4 / 174.6 ms |
| lookupClaims/hit | 200 / 503 | 254 / 5 731 | 5 998 / 0 | 6 000 / 0 |
|  | P50 / P99 | 2 000 / 2 002 ms | 4.0 / 23.4 ms | 3.9 / 31.5 ms |
| getClaim/guest | answered / dropped | 7 097 / 1 879 | 8 994 / 0 | 9 000 / 0 |
|  | 200 / 503 | 3 899 / 3 198 | 8 994 / 0 | 9 000 / 0 |
|  | P50 / P99 | 1 450 / 2 001 ms | 16.0 / 24.9 ms | 15.9 / 33.0 ms |

- not collected: PostgreSQL's own statistics (pg_stat_statements is the owner's, on the host); database statements per request (the driver of make perf-compare reads them from the request log; this test has no server log)
- reading: **Before**, the owner's S1 picture again at a third of its load: 24 connections finish about 148 similar queries a second, 600 are offered, every one waits for a connection until its 2 s deadline and is cancelled, so only 170 misses in 30 s answered and the hits and getClaim (which need a connection too) failed with them; in the second half every request of all three routes was a 503. **After**, the similar step holds at most 4 connections, so the hits and getClaim answer 100 % with P99 23 and 25 ms. The misses answer from the cache once it is warm: all 3 791 of their 503s came in the first half, while the 400 topics were first read (about 45 queries a second through 4 places), and none in the second half; their P99 is 138 ms. 8 places warm the cache faster (2 233 503s) at a higher P99 for everybody (miss 175 ms, getClaim 33 ms); 4 keeps the other routes first, as the owner asked. **What this does not show:** S1 repeats 400 topics, so after the first minute nearly every miss is a cache hit. Pages that never repeat get nothing from the cache: one process then answers at most about 4 ÷ 0.087 s ≈ 46 misses a second here and refuses the rest with 503 at once; the other routes still answer. S1 creates no claims, and every `createClaim` empties the whole similar cache: with claims created every N seconds an entry lives about N seconds, so the hit rate falls with the rate of new claims.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents, and the load is generated in the server's own process: before compares with after, it says nothing about capacity (docs/conventions.md §15). One run per build.

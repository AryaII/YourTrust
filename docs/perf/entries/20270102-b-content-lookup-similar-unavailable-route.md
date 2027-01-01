# A lookup without its similar step answers 200 with similar_unavailable instead of 503 (CI-B-036 (1))
- agent, PR: b-content, #NNN (the PR that adds this file)
- kind: route
- commits: before 757b5ea (main; exported with `git archive origin/main server db` to /tmp, the same test file copied in) → after the commit that adds this file (measured on the working tree just before it)
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents (PostgreSQL and Redis on the owner's host); the server under test and the load generator are one test process
- data: claims 177 431 rows: 100 000 inserted and committed by the test in the title shape of the large perf seed (400 topics), 2 000 of them bound to a URL, plus 77 431 already in the namespace; deleted at the end of every run
- command: YT_PERF_LOOKUP_LOAD=1 YT_PERF_LOOKUP_SECONDS=20 [YT_PERF_LOOKUP_UNIQUE=1] go test -tags integration -count=1 -run TestNfrPerf_LookupMissLoad_Integration -v ./cmd/api/ (in `server/`; the test is `server/cmd/api/lookup_load_integration_test.go`)
- runs: one run of 20 s per build and variant, one sitting (after unique, after topics, before unique, before topics); the production wiring (`newEngine`), a pool of 24, open loop, each request with a 2 s deadline, at most 400 in flight per route; the namespace's route caches cleared before each run. "topics": the miss title is one of S1's 400 topics, as `perf/lib.js`; "unique" (new in this change, `YT_PERF_LOOKUP_UNIQUE=1`): every miss has a title of its own, so no miss is a similar-cache hit and the gate is full nearly all the time
- measured: 2027-01-01T18:20Z to 18:40Z

### The route mix: lookup misses 600/s, lookup hits 200/s, getClaim as a guest 300/s, 20 s. `200u` = 200 with `similar_unavailable: true`

| route | field | before, unique | after, unique | before, topics | after, topics |
|---|---|---|---|---|---|
| lookupClaims/miss | answered / dropped | 11 948 / 0 | 11 965 / 0 | 11 977 / 0 | 11 950 / 0 |
|  | 200 / 200u / 503 | 413 / – / 11 535 | 325 / 11 640 / 0 | 7 986 / – / 3 991 | 7 478 / 4 472 / 0 |
|  | second half: 200 / 200u / 503 | 217 / – / 5 775 | 172 / 5 814 / 0 | 5 672 / – / 320 | 5 434 / 540 / 0 |
|  | P50 / P99 | 6.0 / 206.8 ms | 7.2 / 262.5 ms | 7.8 / 148.8 ms | 9.0 / 167.2 ms |
| lookupClaims/hit | 200 / 503 | 3 995 / 0 | 4 000 / 0 | 4 000 / 0 | 4 000 / 0 |
|  | P50 / P99 | 8.1 / 232.4 ms | 10.3 / 35.5 ms | 7.5 / 25.1 ms | 9.3 / 30.2 ms |
| getClaim/guest | 200 / 503 | 5 988 / 0 | 5 997 / 0 | 5 997 / 0 | 5 996 / 0 |
|  | P50 / P99 | 18.8 / 120.9 ms | 22.3 / 37.5 ms | 17.8 / 27.9 ms | 20.7 / 33.4 ms |

- not collected: PostgreSQL's own statistics (pg_stat_statements is the owner's, on the host); database statements per request (this test has no server log)
- reading: the change is in the status, not the cost. Every lookup the gate refused, or whose similar step ran out of time, was a 503 before and is a 200 with `similar_unavailable` after; no lookup answered 503 in either "after" run. The number of refused lookups is close for unique titles (11 535 → 11 640); for topics it rose (3 991 → 4 472, second half 320 → 540, 200 with candidates 7 986 → 7 478). That difference is not explained: the gate (4 places) and the cache are unchanged, and one run per case cannot tell it from the load of the shared machine. With unique titles about 16 misses a second get their candidates (the rest is refused at once), so pages that never repeat mostly get the flag under this load. The hits and getClaim answer 100 % in all four runs; the before-unique P99 of 232 ms and 121 ms is one run on a shared machine, not a property of the build (the paths they take did not change).
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents, and the load is generated in the server's own process: before compares with after, it says nothing about capacity (docs/conventions.md §15). One run per build and variant.

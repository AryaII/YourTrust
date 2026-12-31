# searchClaims' PostgreSQL fallback: page and total in one statement, and a gate that keeps the pool for the other routes (CI-O-016)
- agent, PR: b-content (a2), PR of this batch
- kind: query (the search statements) and batch (§15 (d): other routes are no longer held up by slow searches; real connections)
- commits: queries: b3052b9 + this batch's change (before = the old SearchClaims and CountSearchClaims verbatim, after = the new SearchClaims, in one transaction); pool: this batch's code with `Gate: nil` (before) and with `NewFallbackGate(MaxFallbackSearches)` (after), so only the gate differs
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev PostgreSQL of the owner's host (other agents' namespaces on it); nothing else ran in namespace a2
- data: queries: table `claims` 172 092 rows (100 000 seeded in the perf seed's title shape, 5 with a rare word, 72 087 already in the namespace; counted inside the transaction, all rolled back); pool: own namespace database, 12 claims added by the test
- command: `YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_search_claims.sql" VARS="rows=100000"`; `go test -tags integration -count=1 -v -run TestNfrPerf_SearchFallbackKeepsPoolForOtherRoutes_Integration ./internal/claim/` (its `t.Logf` line)
- runs: queries 20 per statement after one unmeasured run, medians; pool test 3 after, 3 before, 3 after again (order control)
- measured: 2026-12-31T15:04:34Z (queries), 2026-12-31 about 15:25Z (pool)

**Per request** (the statements one keyword search sends; medians from the table further down):

| keyword | before: page + count, ms (server) | after: page, ms | statements before → after | ratio (before ÷ after) |
|---|---|---|---|---|
| two characters, common (疫苗: 12 500 matches, every claim read) | 412 + 373 = 785 | 417 | 2 → 1 | 1.88× |
| three characters, common (自来水: idx_claims_title_trgm) | 50.2 + 11.1 = 61.3 | 54.8 | 2 → 1 | 1.12× |
| rare (核电站, 5 matches) | 0.334 + 0.307 = 0.641 | 0.333 | 2 → 1 | 1.92× |

**Pool of 8, ES down, every fallback search holds its connection 0.8 s, 40 guests searching in a loop**; then 12 `getClaim` and 12 newest-claims requests at once, each with a 1 s deadline:

| | before (no gate) | after (gate of 4) | after again |
|---|---|---|---|
| other requests answered 200 | 0 of 24 in each of 3 runs (all 500 at the deadline) | 24 of 24 in each of 3 runs | 24 of 24 in each of 3 runs |
| their median, ms (3 runs) | 1 000.5 / 1 001.0 / 1 000.9 (the deadline) | 119.7 / 109.0 / 105.4 | 118.4 / 116.5 / 103.6 |
| their max, ms (3 runs) | 1 000.6 / 1 001.1 / 1 001.1 | 136.8 / 130.6 / 123.6 | 136.7 / 132.9 / 126.6 |
| searches: 200 / 429 | 16 / 64 (429 from the 2 s fallback time) | 8 / about 2 500 (429 at once; the loop sleeps 20 ms after one) | 8 / about 2 500 |

### `server/internal/claim/testdata/explain_search_claims.sql`

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `two_chars_page` | plan (node, index) | `Limit › Seq Scan (claims)` **plan changed** from run 2: Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm | `Limit › Seq Scan (claims)` **plan changed** from run 2: Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm |  |
|  | rows read (≈) / returned | 172092 / 20 | 172092 / 20 | 1.00× (rows read) |
|  | time, ms (median, server) | 412 | 417 | 0.99× |
|  | round trip, ms (median, client) | 411 | 414 | 0.99× |
|  | buffers, hit + read (median) | 6804 | 6804 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `three_chars_page` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 12945 / 20 | 12945 / 20 | 1.00× (rows read) |
|  | time, ms (median, server) | 50.20 | 54.82 | 0.92× |
|  | round trip, ms (median, client) | 51.36 | 54.20 | 0.95× |
|  | buffers, hit + read (median) | 3439 | 3439 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `rare_page` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 5 / 5 | 5 / 5 | 1.00× (rows read) |
|  | time, ms (median, server) | 0.334 | 0.333 | 1.00× |
|  | round trip, ms (median, client) | 1.18 | 1.09 | 1.09× |
|  | buffers, hit + read (median) | 128 | 128 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `two_chars_count` | plan (node, index) | `Aggregate › Seq Scan (claims)` **plan changed** from run 2: Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm | — (not sent any more) |  |
|  | rows read (≈) / returned | 172092 / 1 | — |  |
|  | time, ms (median, server) | 373 | — | — |
|  | round trip, ms (median, client) | 375 | — | — |
|  | buffers, hit + read (median) | 6804 | — | — |
|  | statements per request | 1 | — |  |
| `three_chars_count` | plan (node, index) | `Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | — (not sent any more) |  |
|  | rows read (≈) / returned | 12945 / 1 | — |  |
|  | time, ms (median, server) | 11.07 | — | — |
|  | round trip, ms (median, client) | 11.98 | — | — |
|  | buffers, hit + read (median) | 3439 | — | — |
|  | statements per request | 1 | — |  |
| `rare_count` | plan (node, index) | `Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | — (not sent any more) |  |
|  | rows read (≈) / returned | 5 / 1 | — |  |
|  | time, ms (median, server) | 0.307 | — | — |
|  | round trip, ms (median, client) | 1.00 | — | — |
|  | buffers, hit + read (median) | 128 | — | — |
|  | statements per request | 1 | — |  |

20 runs per statement after one unmeasured run; time and buffers are medians.

- not collected: the route's statements per request from the request log (perf-compare); the count above is from the code: `SetStatementTimeout`, `SetSimilarityThreshold`, `SearchClaims` (+ `CountSearchClaims` only beyond the last match), was `SetSimilarityThreshold`, `SearchClaims`, `CountSearchClaims`
- reading: the plans do not change. A two-character keyword has no trigram, so its page is a full scan (from run 2 the generic plan of the prepared statement uses the trigram index, which then returns every row: about the same cost, before and after alike); what changes is that the count no longer repeats that scan, so one fallback search costs about half. The gate is what keeps the other routes answering: with every search slow, at most 4 connections are in the fallback. ES itself is not slow at this size: on the namespace's index (67 418 documents) a search took 2–8 ms (37–43 ms cold), also for a word with 48 882 hits; the row read is a primary-key read of at most a page.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). The S1 run itself is the owner's (host, large seed).

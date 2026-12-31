# searchClaims' PostgreSQL fallback: page and total in one statement, and a gate that keeps the pool for the other routes (CI-O-016)
- agent, PR: b-content (a2), PR of this batch
- kind: query (the search statements) and batch (§15 (d): other routes are no longer held up by slow searches; real connections)
- commits: queries: b3052b9 + this batch's change (before = the old SearchClaims and CountSearchClaims verbatim, after = the new SearchClaims, in one transaction; `latest_count` and `hydrate_page` are unchanged statements measured for comparison); pool: this batch's code with `Gate: nil` (before) and with `NewFallbackGate(MaxFallbackSearches)` (after), so only the gate differs
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev PostgreSQL of the owner's host (other agents' namespaces on it); nothing else ran in namespace a2
- data: queries: table `claims` 172 560 rows (100 000 seeded in the perf seed's title shape, 5 with a rare word, 72 555 already in the namespace; counted inside the transaction, all rolled back); pool: own namespace database, 12 claims added by the test
- command: `YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_search_claims.sql" VARS="rows=100000"`; `go test -tags integration -count=1 -v -run TestNfrPerf_SearchFallbackKeepsPoolForOtherRoutes_Integration ./internal/claim/` (its `t.Logf` line)
- runs: queries 20 per statement after one unmeasured run, medians; pool test 3 after, 3 before, 3 after again (order control)
- measured: 2026-12-31T15:17:00Z (queries; a first run at 15:04Z on 172 092 rows gave 412 + 373 → 417 ms for the two-character word), 2026-12-31 about 15:25Z (pool, with a 1 s deadline for the other requests; the committed test now uses 2 s, see the last line)

**Per request** (the statements one keyword search sends; medians from the table further down):

| keyword | before: page + count, ms (server) | after: page, ms | statements before → after | ratio (before ÷ after) |
|---|---|---|---|---|
| two characters, common (疫苗: 12 500 matches, every claim read) | 459 + 416 = 875 | 459 | 2 → 1 | 1.91× |
| three characters, common (自来水: idx_claims_title_trgm) | 54.4 + 13.6 = 68.0 | 56.9 | 2 → 1 | 1.19× |
| rare (核电站, 5 matches) | 0.259 + 0.240 = 0.499 | 0.269 | 2 → 1 | 1.86× |

For comparison (unchanged): the row read of an ES page (`ClaimSummariesByIDs`, 20 ids) 0.127 ms; the count of the newest-claims list (`CountLatestClaims`, no keyword, not gated) 13.5 ms, a sequential scan of every claim.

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
| `latest_count` | plan (node, index) | `Aggregate › Seq Scan (claims)` | `Aggregate › Seq Scan (claims)` |  |
|  | rows read (≈) / returned | 172560 / 1 | 172560 / 1 | 1.00× (rows read) |
|  | time, ms (median, server) | 13.15 | 13.52 | 0.97× |
|  | round trip, ms (median, client) | 12.20 | 12.77 | 0.96× |
|  | buffers, hit + read (median) | 7735 | 7735 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `hydrate_page` | plan (node, index) | `Limit › Index Scan claims_pkey (claims)` | `Limit › Index Scan claims_pkey (claims)` |  |
|  | rows read (≈) / returned | 20 / 20 | 20 / 20 | 1.00× (rows read) |
|  | time, ms (median, server) | 0.127 | 0.127 | 1.00× |
|  | round trip, ms (median, client) | 1.04 | 0.958 | 1.08× |
|  | buffers, hit + read (median) | 80 | 80 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `two_chars_page` | plan (node, index) | `Limit › Seq Scan (claims)` **plan changed** from run 2: Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm | `Limit › Seq Scan (claims)` **plan changed** from run 2: Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm |  |
|  | rows read (≈) / returned | 172560 / 20 | 172560 / 20 | 1.00× (rows read) |
|  | time, ms (median, server) | 459 | 459 | 1.00× |
|  | round trip, ms (median, client) | 455 | 457 | 1.00× |
|  | buffers, hit + read (median) | 10141 | 10141 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `three_chars_page` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 12946 / 20 | 12946 / 20 | 1.00× (rows read) |
|  | time, ms (median, server) | 54.36 | 56.93 | 0.95× |
|  | round trip, ms (median, client) | 54.66 | 57.16 | 0.96× |
|  | buffers, hit + read (median) | 6353 | 6353 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `rare_page` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 5 / 5 | 5 / 5 | 1.00× (rows read) |
|  | time, ms (median, server) | 0.259 | 0.269 | 0.96× |
|  | round trip, ms (median, client) | 1.03 | 1.01 | 1.02× |
|  | buffers, hit + read (median) | 98 | 98 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `two_chars_count` | plan (node, index) | `Aggregate › Seq Scan (claims)` **plan changed** from run 2: Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm | — (not sent any more) |  |
|  | rows read (≈) / returned | 172560 / 1 | — |  |
|  | time, ms (median, server) | 416 | — | — |
|  | round trip, ms (median, client) | 416 | — | — |
|  | buffers, hit + read (median) | 10141 | — | — |
|  | statements per request | 1 | — |  |
| `three_chars_count` | plan (node, index) | `Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | — (not sent any more) |  |
|  | rows read (≈) / returned | 12946 / 1 | — |  |
|  | time, ms (median, server) | 13.60 | — | — |
|  | round trip, ms (median, client) | 14.12 | — | — |
|  | buffers, hit + read (median) | 6353 | — | — |
|  | statements per request | 1 | — |  |
| `rare_count` | plan (node, index) | `Aggregate › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | — (not sent any more) |  |
|  | rows read (≈) / returned | 5 / 1 | — |  |
|  | time, ms (median, server) | 0.240 | — | — |
|  | round trip, ms (median, client) | 0.923 | — | — |
|  | buffers, hit + read (median) | 98 | — | — |
|  | statements per request | 1 | — |  |

20 runs per statement after one unmeasured run; time and buffers are medians.

- not collected: the route's statements per request from the request log (perf-compare); from the code: `SetStatementTimeout`, `SetSimilarityThreshold`, `SearchClaims` (+ `CountSearchClaims` only beyond the last match), was `SetSimilarityThreshold`, `SearchClaims`, `CountSearchClaims`
- reading: the plans do not change. A two-character keyword has no trigram, so its page is a full scan (from run 2 the generic plan of the prepared statement uses the trigram index, which then returns every row: about the same cost, before and after alike); what changes is that the count no longer repeats that scan, so one fallback search costs about half. The gate is what keeps the other routes answering: with every search slow, at most 4 connections are in the fallback. ES itself is not slow at this size: on the namespace's index (67 418 documents) a search took 2–8 ms (37–43 ms cold), also for a word with 48 882 hits; the row read is 0.127 ms. The newest-claims count (13.5 ms, not gated) is 34 times cheaper than one two-character fallback search; it is a follow-up, not part of this change.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). The S1 run itself is the owner's (host, large seed). After the review, the committed pool test gives the other requests 2 s and the searches a 5 s statement timeout (margins for a loaded CI machine); with that, no gate still fails (12 of 24 at the 2 s deadline) and the gate passes (24 of 24, median 145 ms, under `-race`).

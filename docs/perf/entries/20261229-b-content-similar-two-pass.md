# The lookup miss's similar step in two passes (0.5, then the configured 0.3) with a per-chunk LIMIT (NFR-PERF, FR-PL-1)
- agent, PR: b-content, #244
- kind: query
- commits: before b2a8249 (its statement kept verbatim in the script as `sim_old`) → after 538ad3a (measured on the working tree just before that commit; the tree was identical to 538ad3a). Before is the same transaction after the script's `-- perf: before` statements; everything rolled back
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents (PostgreSQL on the owner's host); nothing else ran in namespace a2
- data: table `claims`: 167 418 rows (100 000 seeded by the script in the perf seed's title shape, 8 topics x 5 predicates, plus 67 418 already in the namespace; counted inside the transaction, after the seed; all rolled back)
- command: make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_two_pass.sql" VARS="rows=100000" RUNS=20
- runs: 20 per statement after one unmeasured run; medians shown
- measured: 2026-12-29T15:08:23Z

### `server/internal/claim/testdata/explain_similar_two_pass.sql`

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `miss_similar` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 20172 / 5 | 20124 / 5 | 1.00× (rows read) |
|  | time, ms (median, server) | 166 | 72.19 | 2.30× |
|  | round trip, ms (median, client) | 164 | 74.06 | 2.21× |
|  | buffers, hit + read (median) | 3196 | 3200 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `miss_nothing_first_pass` | plan (node, index) | — | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | — | 0 / 0 |  |
|  | time, ms (median, server) | — | 0.766 | — |
|  | round trip, ms (median, client) | — | 2.11 | — |
|  | buffers, hit + read (median) | — | 119 | — |
|  | statements per request | — | 1 |  |
| `miss_weak_first_pass` | plan (node, index) | — | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | — | 20124 / 0 |  |
|  | time, ms (median, server) | — | 64.83 | — |
|  | round trip, ms (median, client) | — | 65.43 | — |
|  | buffers, hit + read (median) | — | 3187 | — |
|  | statements per request | — | 1 |  |
| `miss_nothing` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 0 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 0.709 | 0.719 | 0.99× |
|  | round trip, ms (median, client) | 1.70 | 1.78 | 0.95× |
|  | buffers, hit + read (median) | 119 | 119 | 1.00× |
|  | statements per request | 1 | 1 |  |
| `miss_weak` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 20172 / 5 | 20172 / 5 | 1.00× (rows read) |
|  | time, ms (median, server) | 163 | 129 | 1.26× |
|  | round trip, ms (median, client) | 160 | 129 | 1.24× |
|  | buffers, hit + read (median) | 3184 | 3184 | 1.00× |
|  | statements per request | 1 | 1 |  |

20 runs per statement after one unmeasured run; time and buffers are medians.


- not collected: statements per request of the route: perf-queries measures statements, not routes (perf-compare reads db_queries from the request log)
- reading: the cost at this size is the `similarity()` of every trigram match (20 100 rows for one topic and predicate), done once in the index recheck and again for the order, then a sort of every match for the merge. The GIN index reads the same 20 100 candidates at 0.5 as at 0.3 (its check is an upper bound the shared phrasing passes), so the first pass saves the second `similarity()` and the sort, not the recheck: `miss_similar` 166 → 72 ms (2.3×), the answer complete after the first pass (the load scenario's miss). The per-chunk LIMIT alone: `miss_weak` 163 → 129 ms. **The price:** a miss whose first pass finds fewer than 5 pays both passes. A page that matches nothing: 0.71 → 0.77 + 0.72 ≈ 1.5 ms (+0.8 ms, one more round trip). The worst case, many weak matches and no strong one (`miss_weak`: 20 100 matches at about 0.35, none at 0.5): 163 → 65 + 129 = 194 ms, **1.19× slower**. I kept the two passes because a page that is the same sentence as many claims is what a popular page with an existing claim looks like, and at 0.5 the GIN check (shared trigrams ÷ the page's trigrams ≥ 0.5) already drops weak matches that share less than half of the page's trigrams, before any recheck (that follows from how the check works; this script does not measure such a page); only weak matches that share most trigrams with the page but are much longer pay twice. From what size: the cost grows with the matches, not the table; at the perf seed's 500 claims both passes take under 10 ms.
- not tried, and why: a GiST index with nearest-neighbour order (`<->` with LIMIT, tried in a rolled-back transaction on the same data): 30 ms for `miss_similar` but 14 ms for `miss_nothing` (GIN: 0.7 ms), it orders ties on similarity arbitrarily (the contract's order breaks them by hot_score and age) and needs a migration. A higher threshold or a short-lived answer for a miss change what a user sees (a weaker claim left out; a new claim shown late): not done without a `CI-B-*` entry.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

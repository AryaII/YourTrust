# The lookup miss's similar step (`SimilarClaims`) no longer joins back to `claims` (CI-D-017 (4))
- agent, PR: b-content, #NNN
- kind: query
- commits: before 59a51e9312db (the old statement, kept verbatim in the script) → after bb95632 (the statement of `queries/claim.sql`); both in one transaction
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents (PostgreSQL on the owner's host); nothing else ran in namespace a2
- data: table `claims`: 165 802 rows (100 000 seeded + 65 802 already in the namespace), 76 260 rows (10 000 seeded + 66 260 already there: measured after the merge of main, when other tests had added 458 claims) and 66 302 rows (500 seeded + 65 802, the perf seed's size); titles in the perf seed's shape (40 topics), so one topic matches rows/40 claims; counted inside the transaction, all rolled back
- command: make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_claims.sql" VARS="rows=100000" (and rows=10000, rows=500)
- runs: 20 per statement after one unmeasured run; medians shown
- measured: 2026-12-29T12:43:52Z (100 000), 12:44:02Z (500) and 12:59:21Z (10 000, after the merge of main; same statements)

### 100 000 seeded claims

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `miss_similar` | plan (node, index) | `Limit › Seq Scan (claims) + Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 226101 / 5 | 20100 / 5 | 11.2× (rows read) |
|  | time, ms (median, server) | 160 | 147 | 1.09× |
|  | round trip, ms (median, client) | 152 | 144 | 1.05× |
|  | buffers, hit + read (median) | 14556 | 3271 | 4.45× |
|  | statements per request | 1 | 1 |  |
| `miss_nothing` | plan (node, index) | `Limit › Seq Scan (claims) + Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 3 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 6.43 | 1.56 | 4.13× |
|  | round trip, ms (median, client) | 8.20 | 2.44 | 3.37× |
|  | buffers, hit + read (median) | 765 | 220 | 3.48× |
|  | statements per request | 1 | 1 |  |

### 10 000 seeded claims

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `miss_similar` | plan (node, index) | `Limit › Seq Scan (claims) + Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 78360 / 5 | 2100 / 5 | 37.3× (rows read) |
|  | time, ms (median, server) | 24.73 | 15.97 | 1.55× |
|  | round trip, ms (median, client) | 22.53 | 16.61 | 1.36× |
|  | buffers, hit + read (median) | 2459 | 479 | 5.13× |
|  | statements per request | 1 | 1 |  |
| `miss_nothing` | plan (node, index) | `Limit › Seq Scan (claims) + Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 1 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 0.853 | 0.828 | 1.03× |
|  | round trip, ms (median, client) | 2.02 | 1.75 | 1.15× |
|  | buffers, hit + read (median) | 134 | 133 | 1.01× |
|  | statements per request | 1 | 1 |  |

### 500 seeded claims (the perf seed's size)

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `miss_similar` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm + Index Scan claims_pkey (claims)` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 408 / 5 | 204 / 5 | 2.00× (rows read) |
|  | time, ms (median, server) | 10.30 | 9.28 | 1.11× |
|  | round trip, ms (median, client) | 11.82 | 11.10 | 1.06× |
|  | buffers, hit + read (median) | 4130 | 3314 | 1.25× |
|  | statements per request | 1 | 1 |  |
| `miss_nothing` | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm + Index Scan claims_pkey (claims) [never executed]` | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |  |
|  | rows read (≈) / returned | 0 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 1.96 | 1.94 | 1.01× |
|  | round trip, ms (median, client) | 3.25 | 3.13 | 1.04× |
|  | buffers, hit + read (median) | 248 | 248 | 1.00× |
|  | statements per request | 1 | 1 |  |

- not collected: statements per request of the route: perf-queries measures statements, not routes (the route entry 20261229-b-content-lookup-miss-route.md has db_queries)
- reading: the old statement joined its matches back to `claims` for the columns. When the planner expects many matches (a generic plan of pgx's cached statement, or a common topic in a large table) it does that join as a hash join over a sequential scan of every claim: that is the one seq scan of `claims` per lookup miss a3 saw. The new statement takes the columns in the trigram scan itself, and the seq scan is gone at every size. From what size it matters: at 66 000 claims the custom plan still joins by primary key (1.1×, the route run shows the generic plan scanning even there); at 76 000 the scan reads 78 000 rows and the fix gives 1.55× (24.7 → 16.0 ms) and 5× fewer buffers; at 166 000 buffers fall 4.5× but the time only 1.09× (160 → 147 ms), because then most of it is the `similarity()` recheck of 20 000 candidates that both statements do; a title that matches nothing gains 4× there (6.4 → 1.6 ms). The cost of the old plan grows with the whole table, the new one only with the matches. At the host baseline's 500 claims the scan costs nothing.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

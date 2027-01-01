# The lookup miss's similar step (SimilarClaims) on the owner's large seed shape: one statement, no change to it (S1 rerun 2027-01-01)
- agent, PR: b-content, #NNN
- kind: query
- commits: 811a3e8 (the statement is main's at 0ae159e, unchanged by this PR; this is the measurement the owner asked for, not a before-and-after)
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents (PostgreSQL on the owner's host); nothing else ran in namespace a2
- data: claims 173 780 rows: 100 000 inserted by the script in the exact title shape of `server/cmd/worker/seed_perf_large.go` ("[压测] L000123 号：网传<place><term><suffix>", 400 topics of 250 claims) plus 73 780 already in the namespace; counted inside the transaction, all rolled back
- command: YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_large_seed.sql" VARS="rows=100000" RUNS=20
- runs: 20 per statement after one unmeasured run; medians shown
- measured: 2027-01-01T13:20:51Z

### `server/internal/claim/testdata/explain_similar_large_seed.sql`

| query | field | after (main's statement) |
|---|---|---|
| `s1_miss_first_pass` (S1's miss: one chunk, the topic; threshold 0.5) | plan (node, index) | `Limit › Bitmap Heap Scan (claims) + Bitmap Index Scan idx_claims_title_trgm` |
|  | rows read (≈) / returned | 20 104 / 5 |
|  | time, ms (median, server) | 80.13 |
|  | round trip, ms (median, client) | 81.01 |
|  | buffers, hit + read (median) | 2 472 |
| `s1_miss_at_0_3` (the same at the configured 0.3, only when the first pass is short) | rows read (≈) / returned | 21 104 / 5 |
|  | time, ms (median, server) | 97.76 |
|  | buffers, hit + read (median) | 3 984 |
| `page_13_chunks_first_pass` (a news page: 3 title chunks, 10 snippet chunks) | rows read (≈) / returned | 24 609 / 5 |
|  | time, ms (median, server) | 165 |
|  | buffers, hit + read (median) | 11 363 |
| `page_13_chunks_at_0_3` | rows read (≈) / returned | 61 932 / 5 |
|  | time, ms (median, server) | 353 |
|  | buffers, hit + read (median) | 15 274 |

Also measured once, by hand, in a rolled-back transaction on the same data (psql, not in the script): a GiST index
`gist_trgm_ops` on `claims.title` (built in 1.2 s) with `ORDER BY title <-> $1 LIMIT 5`: 19.0 ms for the S1 miss,
15.6 ms for a title that matches nothing (GIN: under 1 ms).

- not collected: statements per request of the route (perf-queries measures statements; the route is in `20270101-b-content-lookup-miss-gate-cache-route.md`)
- reading: **how many chunks:** S1's miss sends only a title, the claim's topic, with no site separator: one chunk, and the first pass at 0.5 already finds 250 claims, so one statement. A real page with a snippet sends up to 16 (here 13). **Where the time goes:** the GIN index returns 20 104 candidates in about 5 ms (every claim with the same 9-character suffix passes its upper-bound check: 8 of the page's 16 trigrams), and the recheck computes `similarity()` for each of them (the other 75 ms) to keep 250. So one miss costs about 80 ms of PostgreSQL CPU at this size; 600 misses a second would need about 48 CPU-seconds a second. No change of this statement reaches that; not running it does (the cache of the route entry). The GiST nearest-neighbour order is 4× cheaper for a match but 20× dearer for no match, gives ties in any order (the contract breaks ties by hot_score) and needs a migration: `docs/contract-issues.md` CI-B-036 (3).
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: it says nothing about capacity on the owner's host (docs/conventions.md §15)

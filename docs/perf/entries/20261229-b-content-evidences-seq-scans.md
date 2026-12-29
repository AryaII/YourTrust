# Why a logged-in claim detail scanned `evidences` sequentially in a3's trial (CI-D-017 (4)): no change
- agent, PR: b-content, #NNN
- kind: query (a diagnosis; nothing was changed, so there is no "after")
- commits: 59a51e9312db (origin/main)
- machine: sandbox a2 (24 CPUs, 20 GiB); shared with: the shared dev middleware of the other agents
- data: a temporary table `evidences` (`LIKE public.evidences INCLUDING ALL`, which shadows the real table inside the transaction) filled with the first N rows of the namespace's 14 209 evidence items, `ANALYZE`d; N = 0, 50, 200, 500, 1 000, 3 000, 14 000
- command: psql "$YT_TEST_PG_DSN" in one transaction ending in ROLLBACK: `CREATE TEMP TABLE evidences (LIKE public.evidences INCLUDING ALL) ON COMMIT DROP; INSERT … LIMIT N; ANALYZE evidences;` then `EXPLAIN` of `CountActiveEvidences` and `RecentEvidenceCounts` (queries/claim.sql) for one claim
- runs: one plan per size (plans only, no timings)

Which statements read `evidences` on a logged-in claim detail (traced with a pgx tracer through the production wiring): only on a claim-page cache miss, the three of the shared page (`CountActiveEvidences`, `RecentEvidenceCounts`, `RecentClaimParticipants`); a cache hit reads `users`, `votes` and `favourites` only. A guest's miss reads the same three.

| rows in `evidences` | `CountActiveEvidences` | `RecentEvidenceCounts` |
|---|---|---|
| 0 (analyzed) | Seq Scan | Seq Scan |
| 50 | Seq Scan | Seq Scan |
| 200 | Seq Scan | Index Scan idx_evidences_claim |
| 500 and more | Index Scan idx_evidences_claim | Index Scan idx_evidences_claim |

On the namespace's real table (14 209 rows), 1 000 logged-in claim details at 50 QPS sent 0 sequential scans of `evidences` and 1 344 index scans (3 per page-cache miss), and the route comparison of `20261229-b-content-lookup-miss-route.md` sent 0 in both builds.

- not collected: timings: a sequential scan of a table of one or two pages costs about what the index probe costs; the point is which plan is chosen
- reading: the cause is not a missing index. `make perf-seed` writes no evidence, so in a fresh namespace `evidences` holds only the few rows tests left, and on a table of one or two pages PostgreSQL rightly prefers a sequential scan. About 1.5 per detail is 3 statements on about every second request missing the 60 s page cache (500 claims). It is cheap and goes away by itself once the table has a few hundred rows. To make the load scenario read `evidences` as production will, the perf seed should add evidence items (a3's `seed-perf`; proposed in CI-B-029).
- limits: plans only; a sandbox run says nothing about capacity (docs/conventions.md §15)

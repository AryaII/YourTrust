# idx_claims_creator (migration 0016): getUserProfile's claims_count and listMyClaims (CI-B-025 (3))
- agent, PR: b-content, #211 (copied into this format later, CI-O-006; measured 2026-12-28)
- kind: query
- commits: before 997beb6 → after be2fd83 (both from one sitting: "before" is the same transaction after `DROP INDEX idx_claims_creator`)
- machine: sandbox a2 (shares the CPUs with the other agents' sandboxes; middleware shared with the other namespaces)
- data: seeded in one transaction that ends in ROLLBACK: 5 000 authors × 20 claims (100 000 claims, two of each author's 20 folded); about 160 000 claims in the table with the namespace's existing rows
- command: `psql "$YT_TEST_PG_DSN" -X -q -f server/internal/claim/testdata/explain_my_claims.sql` (`EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` of `AuthorCounts`, `CountMyClaims` and `ListMyClaims` for one author)
- runs: 1 per query, by hand (before `make perf-queries` existed)

| | Before (no index) | After (idx_claims_creator) | Ratio |
|---|---|---|---|
| plan (node, index) | Parallel Seq Scan on claims (all three queries) | count: Index Only Scan on `idx_claims_creator`; list: Index Scan on `idx_claims_creator` + Sort of 20 rows | |
| rows read / returned | the whole table (~160 000) / 1 (count), 20 (list) | one author's rows / 1 (count), 20 (list) | |
| time, ms | 9–10 | count 0.05, list 0.04 | ~200× |
| buffers (hit + read) | not collected | not collected | |
| statements per request | 2 (page + total) | 2 (page + total) | |

- not collected: buffers (the script prints them; they were not copied at the time); a median (one run by hand); statements per request is by construction (the code sends two), not counted.
- reading: without the index every profile and 「我发起的」 page reads the whole claims table; with it the cost is one author's rows. It matters from a few thousand claims.
- limits: a sandbox run on shared CPUs; it compares before with after and says nothing about capacity.

# Reopen scan (claim.ReopenCandidates): idx_claims_final_due (migration 0014) and the split into two halves (CI-B-021 (9))
- agent, PR: b-content, #204 (copied into this format later, CI-O-006; measured 2026-12-27)
- kind: query (a job that runs every minute)
- commits: before ead5790 (single query with an OR) → after 7031501 (two halves merged in Go)
- machine: sandbox a2 (shares the CPUs with the other agents' sandboxes; middleware shared with the other namespaces)
- data: seeded in one transaction that ends in ROLLBACK: 57 000 claims (50 000 final with `due_at` over the last ~35 days, 500 of them with an item after it = the candidates; 2 000 provisional, 100 with an item inside the window; 5 000 without a verdict) and 114 600 evidence rows; plus the namespace's existing test rows
- command: `psql "$YT_TEST_PG_DSN" -X -q -f server/internal/claim/testdata/explain_reopen_candidates.sql` (`EXPLAIN ANALYZE`, first page of 100; "without the index" = the same transaction after `DROP INDEX idx_claims_final_due`)
- runs: 1 per query, by hand (before `make perf-queries` existed)

| | Before (single OR query, with the index) | After (provisional half + final half) | Ratio |
|---|---|---|---|
| plan (node, index) | BitmapOr over `idx_claims_provisional_due` and `idx_claims_final_due`, an EXISTS probe on evidences per final claim, then Sort | provisional: along `idx_claims_provisional_due`; final: Index Only Scan on `idx_claims_final_due` in order, semi-join, stops at 100 hits | |
| rows read / returned | 50 324 evidence probes / 100 | final half: 9 369 claims walked / 100 | — (different units) |
| time, ms | 251 | 39 + 44 = 83 | 3.0× |
| buffers (hit + read) | not collected | not collected | |
| statements per request | 1 | 2 | |

Same sitting, without the index: single query 397 ms (walks `idx_claims_hot`); final half 57 ms. A later page (cursor 10 days back): single 73 ms (199 ms without the index), final half 61 ms.

- not collected: buffers (the plans were read for node and time only); a median (one run by hand); statements per request is by construction, not counted.
- reading: the OR query did use the index but could not stop early: the bitmap scan needs a sort after probing every final claim. Most of the gain comes from the split (the final half is 57 ms even without the index). It matters from tens of thousands of final claims.
- limits: a sandbox run on shared CPUs; it compares before with after and says nothing about capacity.

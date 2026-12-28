# Migration 0012: `idx_bounties_list_reward` and `idx_bounties_taker` for `listBounties` (CI-A-021)
- agent, PR: a-ledger, #168 (measured 2026-12-26; copied here from `server/internal/bounty/README.md` on 2026-12-28, CI-O-006)
- kind: query
- commits: before = 190b629 with the two indexes dropped inside the measuring transaction → after = 190b629 (migration 0012 applied); the `DROP INDEX` is rolled back at the end
- machine: sandbox a1 (agent container on the owner's PC); PostgreSQL is the shared dev middleware on the host, namespace a1 database, no tests running
- data: `bounties` 43 457 rows, 2 383 of them `open`; the taker of the `mine=taken` query has 19 ended bounties (rows left by the integration tests)
- command: `psql "$YT_TEST_PG_DSN" -X -v taker=<taker_id> -f server/internal/bounty/testdata/explain_list_indexes.sql` (one transaction, `EXPLAIN (ANALYZE, BUFFERS)` of the prepared sqlc queries `ListBountiesRewardDesc` and `ListBountiesNewest`, page 1 of 20, ends in `ROLLBACK`)
- runs: one run of each plan (before the §15 rule asked for 5 or more); the times are that single run, not a median

`status=open&sort=reward_desc`, page 1:

| | Before | After | Ratio |
|---|---|---|---|
| plan (node, index) | Bitmap Heap Scan via `idx_bounties_scan_deadline` → top-N heapsort | Index Scan `idx_bounties_list_reward` → incremental sort on `id` | |
| rows read / returned | 2 383 read (493 removed by the filter) / 20 | 21 read / 20 | ≈ 113 : 1 read |
| planner cost | 1 960 | 48.6 | ≈ 40 : 1 |
| time, ms (one run) | 4.1 | 0.18 | ≈ 23 : 1 |
| buffers (hit + read) | 780 | 34 | ≈ 23 : 1 |
| statements per request | not collected: not measured then (CI-O-007 came later) | | |

`mine=taken` without a status, page 1:

| | Before | After | Ratio |
|---|---|---|---|
| plan (node, index) | Seq Scan on `bounties` → sort | Index Scan `idx_bounties_taker` → incremental sort on `id` | |
| rows read / returned | 43 457 read (43 438 removed by the filter) / 19 | 19 read / 19 | ≈ 2 287 : 1 read |
| planner cost | 2 250 | 40.4 | ≈ 56 : 1 |
| time, ms (one run) | 3.3 | 0.09 | ≈ 37 : 1 |
| buffers (hit + read) | 1 707 | 6 | ≈ 285 : 1 |
| statements per request | not collected: not measured then (CI-O-007 came later) | | |

- not collected: the median of 20 runs (`make perf-queries` did not exist; one run each); the hit/read split of the buffers (only the total was written down); statements per request (no counter before CI-O-007).
- reading: without the indexes the cost grows with the number of `open` bounties (reward order) or with the whole table (a taker's list without a status); with them it is a page of index entries whatever the table size. At 43 000 rows both were still under 5 ms, so the gain matters for load and for growth, not for a single request today.
- limits: a sandbox run against shared middleware; one run per plan; the numbers compare the plans and say nothing about capacity.

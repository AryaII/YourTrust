# Migration 0020 (`idx_service_ratings_to_user`) for `PublicProfile.service_rating` (`bounty.ServiceRatingOf`, CI-A-031 (4))
- agent, PR: a-ledger, the CI-A-031 PR (number in its description)
- kind: query
- commits: before a3ee0cd (`DROP INDEX idx_service_ratings_to_user` inside the script's transaction, rolled back) → after a3ee0cd (migration 0020 applied)
- machine: sandbox a1 (24 CPUs, 20 GiB); shared with: the shared dev PostgreSQL on the host (namespace a1), other agents may use the host at the same time
- data: three seeds of the script, `rows` = 1 000 / 10 000 / 100 000 completed bounties over 5 000 users → service_ratings 1 584 / 15 084 / 150 084 rows; bounty_events 262 476 / 271 476 / 361 476 rows (the namespace's test rows plus the seed; counted inside the transaction, all rolled back). The user asked about receives 0 / 4 / 40 ratings ("rows read" after the change counts those ratings plus their joined completion events: 0 / 8 / 80).
- command: make perf-queries SCRIPTS="server/internal/bounty/testdata/service_rating_of.sql" VARS="rows=<1000|10000|100000>" RUNS=20
- runs: 20 per statement after one unmeasured run; medians shown
- measured: 2026-12-29T15:06:26Z, 15:06:29Z, 15:06:40Z

### `server/internal/bounty/testdata/service_rating_of.sql`

In every run the EXISTS branch (the scan of `uq_service_ratings`) never executed: every rating the user received was already outside the 7-day window; it is one index probe per rating inside the window, the same before and after.

| service_ratings rows | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| 1 584 | plan (node, index) | `Aggregate › Seq Scan (service_ratings) + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` | `Aggregate › Index Scan idx_service_ratings_to_user (service_ratings) + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` |  |
|  | rows read (≈) / returned | 1 584 / 1 | 0 / 1 | — (rows read) |
|  | time, ms (median, server) | 0.097 | 0.022 | 4.41× |
|  | round trip, ms (median, client) | 0.835 | 0.750 | 1.11× |
|  | buffers, hit + read (median) | 32 | 2 | 16.0× |
| 15 084 | plan (node, index) | `Aggregate › Seq Scan (service_ratings) + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` | `Aggregate › Bitmap Heap Scan (service_ratings) + Bitmap Index Scan idx_service_ratings_to_user + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` |  |
|  | rows read (≈) / returned | 15 088 / 1 | 8 / 1 | 1 886× (rows read) |
|  | time, ms (median, server) | 0.810 | 0.050 | 16.4× |
|  | round trip, ms (median, client) | 1.84 | 0.761 | 2.42× |
|  | buffers, hit + read (median) | 337 | 22 | 15.3× |
| 150 084 | plan (node, index) | `Aggregate › Seq Scan (service_ratings) + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` | `Aggregate › Bitmap Heap Scan (service_ratings) + Bitmap Index Scan idx_service_ratings_to_user + Index Scan idx_bounty_events_bounty (bounty_events) + Index Only Scan uq_service_ratings (service_ratings)` |  |
|  | rows read (≈) / returned | 150 124 / 1 | 80 / 1 | 1 877× (rows read) |
|  | time, ms (median, server) | 8.32 | 0.279 | 29.8× |
|  | round trip, ms (median, client) | 9.78 | 1.41 | 6.96× |
|  | buffers, hit + read (median) | 3 365 | 207 | 16.3× |
|  | statements per request | 1 | 1 |  |

- not collected: statements per request of the route: perf-queries measures statements, not routes (perf-compare reads db_queries from the request log); `getUserProfile` is not a load-scenario route (`perf/config.json`)
- reading: without the index the read scans the whole table, so its cost grows with all ratings ever given (8.3 ms at 150 000 ratings); with it the cost follows only the ratings the user received. At about 1 500 ratings the gain (0.1 ms server, 0.08 ms round trip) is below what a request notices; from about 15 000 ratings the round trip halves, and at 150 000 it is 7× shorter. Ratings are new (FR-BT-8, #237), so the table is small for now and the index is insurance for its growth.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)

# `idx_notifications_user_read` (migration 0001): the notification list and the unread counts, with and without the index
- agent, PR: d-ai, the PR of `make perf-queries` (CI-O-006); the "before" CI-O-006 asked for (the index exists since 0001, so "before" is the same transaction after `DROP INDEX`)
- kind: query
- commits: 828f123e6de3 + this PR's uncommitted tool (before = the same transaction after `DROP INDEX idx_notifications_user_read`, rolled back)
- machine: sandbox a3 (24 CPUs, 20 GiB, WSL2); PostgreSQL is the shared dev middleware on the owner's host (namespace a3's test database), reached over the container network; other agents' namespaces share that server
- data: per size below; seeded by the script (5 000 users, N notifications spread over them, a third unread; the user asked about has N/5 000); all rolled back
- command: `make perf-queries SCRIPTS="perf/queries/notifications_user_read.sql" VARS="rows=N" RUNS=20`, N = 10 000, 100 000, 500 000
- runs: 20 per statement after one unmeasured run; medians shown; the three sizes minutes apart
- measured: 2026-12-28, 18:53–18:56 UTC

**10000 notifications** (notifications 10000 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `list_all` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 10000 / 2 | 2 / 2 | 5000× (rows read) |
|  | time, ms (median, server) | 0.399 | 0.024 | 16.6× |
|  | round trip, ms (median, client) | 1.21 | 0.729 | 1.65× |
|  | buffers, hit + read (median) | 150 | 4 | 37.5× |
|  | statements per request | 1 | 1 |  |
| `list_unread` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Index Scan idx_notifications_user_read (notifications)` |  |
|  | rows read / returned | 10000 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 0.404 | 0.018 | 22.4× |
|  | round trip, ms (median, client) | 1.20 | 0.702 | 1.71× |
|  | buffers, hit + read (median) | 150 | 2 | 75.0× |
|  | statements per request | 1 | 1 |  |
| `count_all` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 10000 / 1 | 2 / 1 | 5000× (rows read) |
|  | time, ms (median, server) | 0.391 | 0.022 | 17.4× |
|  | round trip, ms (median, client) | 1.17 | 0.685 | 1.71× |
|  | buffers, hit + read (median) | 150 | 4 | 37.5× |
|  | statements per request | 1 | 1 |  |
| `count_unread` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Index Only Scan idx_notifications_user_read (notifications)` |  |
|  | rows read / returned | 10000 / 1 | 0 / 1 | — (rows read) |
|  | time, ms (median, server) | 0.398 | 0.018 | 22.1× |
|  | round trip, ms (median, client) | 1.19 | 0.665 | 1.79× |
|  | buffers, hit + read (median) | 150 | 2 | 75.0× |
|  | statements per request | 1 | 1 |  |

**100000 notifications** (notifications 100000 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `list_all` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 100000 / 20 | 20 / 20 | 5000× (rows read) |
|  | time, ms (median, server) | 4.68 | 0.038 | 123× |
|  | round trip, ms (median, client) | 5.94 | 0.789 | 7.53× |
|  | buffers, hit + read (median) | 1642 | 25 | 65.7× |
|  | statements per request | 1 | 1 |  |
| `list_unread` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 100000 / 6 | 6 / 6 | 16667× (rows read) |
|  | time, ms (median, server) | 4.73 | 0.028 | 169× |
|  | round trip, ms (median, client) | 5.77 | 0.751 | 7.67× |
|  | buffers, hit + read (median) | 1642 | 9 | 182× |
|  | statements per request | 1 | 1 |  |
| `count_all` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 100000 / 1 | 20 / 1 | 5000× (rows read) |
|  | time, ms (median, server) | 4.67 | 0.032 | 146× |
|  | round trip, ms (median, client) | 5.83 | 0.749 | 7.79× |
|  | buffers, hit + read (median) | 1642 | 25 | 65.7× |
|  | statements per request | 1 | 1 |  |
| `count_unread` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 100000 / 1 | 6 / 1 | 16667× (rows read) |
|  | time, ms (median, server) | 4.71 | 0.025 | 188× |
|  | round trip, ms (median, client) | 5.73 | 0.713 | 8.04× |
|  | buffers, hit + read (median) | 1642 | 9 | 182× |
|  | statements per request | 1 | 1 |  |

**500000 notifications** (notifications 500000 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `list_all` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 499998 / 20 | 100 / 20 | 5000× (rows read) |
|  | time, ms (median, server) | 14.59 | 0.090 | 161× |
|  | round trip, ms (median, client) | 16.24 | 0.817 | 19.9× |
|  | buffers, hit + read (median) | 9195 | 126 | 73.0× |
|  | statements per request | 1 | 1 |  |
| `list_unread` | plan (node, index) | `Limit › Seq Scan (notifications)` | `Limit › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 500001 / 20 | 33 / 20 | 15152× (rows read) |
|  | time, ms (median, server) | 16.05 | 0.048 | 334× |
|  | round trip, ms (median, client) | 17.97 | 0.761 | 23.6× |
|  | buffers, hit + read (median) | 9195 | 42 | 219× |
|  | statements per request | 1 | 1 |  |
| `count_all` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 499998 / 1 | 100 / 1 | 5000× (rows read) |
|  | time, ms (median, server) | 15.11 | 0.074 | 203× |
|  | round trip, ms (median, client) | 16.77 | 0.781 | 21.5× |
|  | buffers, hit + read (median) | 9105 | 126 | 72.3× |
|  | statements per request | 1 | 1 |  |
| `count_unread` | plan (node, index) | `Aggregate › Seq Scan (notifications)` | `Aggregate › Bitmap Heap Scan (notifications) + Bitmap Index Scan idx_notifications_user_read` |  |
|  | rows read / returned | 500001 / 1 | 33 / 1 | 15152× (rows read) |
|  | time, ms (median, server) | 15.38 | 0.040 | 389× |
|  | round trip, ms (median, client) | 16.81 | 0.717 | 23.4× |
|  | buffers, hit + read (median) | 9105 | 42 | 217× |
|  | statements per request | 1 | 1 |  |

- not collected: statements per request of the route (`listNotifications` sends a list and a count; `/me` sends `CountUnreadNotifications`; the request log's `db_queries` arrives with CI-O-007)
- reading: without the index every one of the four statements is a sequential scan of the whole table; with it they read the user's rows only. The difference grows with the table: about 0.4 ms at 10 000 rows (17–22× on the server, 1.7× on the round trip), 4.7 ms at 100 000 (120–190×, 7.5–8×), 15 ms at 500 000 (160–390×, 20–24×). The index matters from about 10 000 notifications, and the unread count of `/me` (an index-only scan at small sizes) is the statement that gains most.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). The 500 000 seed is about a hundred notifications per user; a real distribution with a few heavy users would give their pages more rows to sort.

# idx_notifications_user_read: the unread count (UserMe.unread_notifications) and listNotifications (CI-C-016 (5))
- agent, PR: b-content, #218 (copied into this format later, CI-O-006; measured 2026-12-28)
- kind: query
- commits: before: not collected → after e058149 (the index is in migration 0001; no plan without it was taken)
- machine: sandbox a2 (shares the CPUs with the other agents' sandboxes; middleware shared with the other namespaces)
- data: 100 087 notifications rows: 400 users × 250, 20 % unread
- command: `EXPLAIN ANALYZE` of `UnreadCount`, of a `ListNotifications` page and of the page with `unread_only`, typed in psql (no script was kept)
- runs: 1 per query, by hand

| | Before | After (idx_notifications_user_read) | Ratio |
|---|---|---|---|
| plan (node, index) | not collected | count: Bitmap Index Scan, `Index Cond: user_id = … AND read_at IS NULL`; page: Bitmap Index Scan on the `user_id` prefix + top-N heapsort; `unread_only`: the same on `read_at IS NULL` | |
| rows read / returned | not collected | count 50 / 1; page 250 / one page; `unread_only` 50 / one page | |
| time, ms | not collected | count 0.08; page 0.3; `unread_only` 0.09 | |
| buffers (hit + read) | not collected | not collected | |
| statements per request | not collected | 1 (the count, on getMe); 2 (page + total) | |

- not collected: every "before" field: the index came with the table and no plan without it was taken; a3 measures it with the tool (brief Update 2026-12-29, 2). Buffers and a median: not recorded at the time.
- reading: the count is served from the index alone; a page sorts one user's rows (250 here). No comparison yet.
- limits: a sandbox run on shared CPUs; it says nothing about capacity.

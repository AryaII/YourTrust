-- notifications_user_read.sql: idx_notifications_user_read (migration 0001, the "before" CI-O-006 asked for) with and
-- without the index, for listNotifications and UserMe.unread_notifications: ListNotifications, ListUnreadNotifications,
-- CountNotifications and CountUnreadNotifications of server/internal/notification/queries/notification.sql, verbatim.
-- One transaction that ends in ROLLBACK: the seed rows and the dropped index come back.
--   make perf-queries SCRIPTS=perf/queries/notifications_user_read.sql VARS="rows=200000"
-- Seed: :'rows' notifications over 5 000 users (rows/5 000 each, a third of them unread); the user asked about is
-- ZZNU…0001. Run ONLY on your own namespace's test database with nothing else running: DROP INDEX holds an ACCESS
-- EXCLUSIVE lock on notifications until the rollback.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
SELECT 'ZZNU' || lpad(g::text, 22, '0'), 'ntfplan' || g, 'ntfplan' || g || '@example.org', now(), now()
FROM generate_series(1, 5000) g;
INSERT INTO notifications (id, user_id, type, payload, read_at, created_at, updated_at)
SELECT 'ZZNN' || lpad(g::text, 22, '0'), 'ZZNU' || lpad((g % 5000 + 1)::text, 22, '0'), 'bounty_taken', '{}',
       CASE WHEN g % 3 = 0 THEN NULL ELSE now() - make_interval(mins => g) END,
       now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
ANALYZE users;
ANALYZE notifications;
PREPARE list_all(bpchar, int, int) AS
SELECT id, type, payload, read_at, created_at FROM notifications
WHERE user_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3;
PREPARE list_unread(bpchar, int, int) AS
SELECT id, type, payload, read_at, created_at FROM notifications
WHERE user_id = $1 AND read_at IS NULL
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3;
PREPARE count_all(bpchar) AS
SELECT count(*) FROM notifications WHERE user_id = $1;
PREPARE count_unread(bpchar) AS
SELECT count(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL;

-- perf: after
\echo ===== WITH idx_notifications_user_read
-- perf: query list_all
EXECUTE list_all('ZZNU0000000000000000000001', 20, 0);
-- perf: query list_unread
EXECUTE list_unread('ZZNU0000000000000000000001', 20, 0);
-- perf: query count_all
EXECUTE count_all('ZZNU0000000000000000000001');
-- perf: query count_unread
EXECUTE count_unread('ZZNU0000000000000000000001');

-- perf: before
\echo ===== WITHOUT idx_notifications_user_read (dropped in this transaction)
DROP INDEX idx_notifications_user_read;
-- perf: query list_all
EXECUTE list_all('ZZNU0000000000000000000001', 20, 0);
-- perf: query list_unread
EXECUTE list_unread('ZZNU0000000000000000000001', 20, 0);
-- perf: query count_all
EXECUTE count_all('ZZNU0000000000000000000001');
-- perf: query count_unread
EXECUTE count_unread('ZZNU0000000000000000000001');
ROLLBACK;

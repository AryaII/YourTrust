-- Module notification (FR-AC-5, CI-C-016 (4)(5)): the notifications table. Agent B.

-- name: MarkEventProcessed :execrows
-- A notifier's processed_events row, on the transaction that writes its notifications; 0 rows = handled before.
INSERT INTO processed_events (consumer_group, event_id, processed_at) VALUES (@consumer_group, @event_id, @now)
ON CONFLICT DO NOTHING;

-- name: InsertNotification :exec
INSERT INTO notifications (id, user_id, type, payload, created_at, updated_at)
VALUES (@id, @user_id, @type, @payload, @now, @now);

-- name: ListNotifications :many
-- listNotifications: the caller's rows, newest first (idx_notifications_user_read on the user_id prefix).
SELECT id, type, payload, read_at, created_at FROM notifications
WHERE user_id = @user_id
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: ListUnreadNotifications :many
-- listNotifications with unread_only: read_at IS NULL is part of the index condition (user_id, read_at).
SELECT id, type, payload, read_at, created_at FROM notifications
WHERE user_id = @user_id AND read_at IS NULL
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountNotifications :one
SELECT count(*) FROM notifications WHERE user_id = @user_id;

-- name: CountUnreadNotifications :one
-- UserMe.unread_notifications and the unread_only total: an index-only scan of idx_notifications_user_read.
SELECT count(*) FROM notifications WHERE user_id = @user_id AND read_at IS NULL;

-- name: MarkNotificationsRead :execrows
-- markNotificationsRead with ids: only the caller's unread rows among them; other ids are ignored.
UPDATE notifications SET read_at = @now, updated_at = @now
WHERE user_id = @user_id AND id = ANY(@ids::bpchar[]) AND read_at IS NULL;

-- name: MarkAllNotificationsRead :execrows
UPDATE notifications SET read_at = @now, updated_at = @now
WHERE user_id = @user_id AND read_at IS NULL;

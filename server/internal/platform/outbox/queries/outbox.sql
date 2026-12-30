-- name: InsertOutboxEvent :exec
INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, event_version, topic, partition_key, payload, headers)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: CountPendingOutboxEvents :one
-- outbox_pending (platform/metrics, CI-O-010): rows the relay has not sent yet. The partial index
-- idx_outbox_pending_seq (WHERE status = 'pending') serves it, so it reads the backlog only, never the sent rows.
SELECT count(*) FROM outbox_events WHERE status = 'pending';

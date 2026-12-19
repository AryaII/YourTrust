-- name: InsertOutboxEvent :exec
INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, event_version, topic, partition_key, payload, headers)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

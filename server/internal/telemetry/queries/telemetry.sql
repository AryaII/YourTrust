-- Module telemetry (agent D, NFR-EVT). Tables: telemetry_events (partitioned by day on event_time).

-- name: InsertEvents :execrows
-- One statement per batch (telemetry-writer, up to 500 events): rows is a JSON array of objects with the column
-- names below. Idempotent on (event_id, event_time); a duplicate inside the same batch is skipped as well.
INSERT INTO telemetry_events (event_id, event_name, event_time, received_at, user_id, anon_id, session_id, client,
                              app_version, request_id, props)
SELECT x.event_id, x.event_name, x.event_time, COALESCE(x.received_at, now()), x.user_id, x.anon_id, x.session_id,
       x.client, x.app_version, x.request_id, COALESCE(x.props, '{}'::jsonb)
FROM jsonb_to_recordset(sqlc.arg(rows)::jsonb) AS x(event_id uuid, event_name text, event_time timestamptz,
                                                    received_at timestamptz, user_id text, anon_id text,
                                                    session_id text, client text, app_version text,
                                                    request_id text, props jsonb)
ON CONFLICT DO NOTHING;

-- name: ListDayPartitions :many
-- The day partitions of telemetry_events (telemetry_events_pYYYYMMDD), oldest first.
SELECT c.relname::text AS name
FROM pg_catalog.pg_inherits i
JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
WHERE i.inhparent = 'telemetry_events'::regclass
  AND c.relname ~ '^telemetry_events_p[0-9]{8}$'
ORDER BY c.relname;

-- name: DefaultPartitionDays :many
-- The UTC days that still have rows in the default partition (late, early or far-off event_time values).
SELECT DISTINCT (event_time AT TIME ZONE 'UTC')::date AS day
FROM telemetry_events_default
ORDER BY day;

-- name: DeleteDefaultBefore :execrows
-- Retention for rows that never got a day partition: everything in the default partition older than the cut.
DELETE FROM telemetry_events_default WHERE event_time < sqlc.arg(cut)::timestamptz;

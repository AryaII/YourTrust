-- 0004_outbox_seq.down.sql — 去掉 seq 列和它的序列
-- Drops the seq column and its sequence (the sequence is owned by the column, so it goes with it).
DROP INDEX IF EXISTS idx_outbox_pending_seq;
ALTER TABLE outbox_events DROP COLUMN IF EXISTS seq;
DROP SEQUENCE IF EXISTS outbox_events_seq_seq;

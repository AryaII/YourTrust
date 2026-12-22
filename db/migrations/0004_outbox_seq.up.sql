-- 0004_outbox_seq.up.sql — outbox_events 加递增序号 seq，转发按 seq 排序（CI-D-002 (7)，负责人 2026-12-22 决定）
-- Adds an increasing sequence number to outbox_events; the relay orders by it (CI-D-002 (7)).
-- 为什么：created_at = now() 是写入事务的“开始”时间。事务 2 先开始、后拿到业务行锁时，它写出的事件会排在事务 1 之前，
-- 同一个聚合（例如同一个悬赏）的事件就会乱序。seq 在 INSERT 时才取值，这时业务行锁已经拿到，所以同一聚合内的顺序是对的。
-- Why: created_at is the START of the writing transaction, so a later event of one aggregate can sort before an earlier one.
-- seq is taken at INSERT, after the business row lock, so the order within one aggregate is the order of the changes.
-- 已有的行按 (created_at, ctid) 的现有顺序补号，之后由序列接着发号。
-- Existing rows are numbered in their current (created_at, ctid) order; the sequence continues after them.
CREATE SEQUENCE outbox_events_seq_seq;
ALTER TABLE outbox_events ADD COLUMN seq bigint;
UPDATE outbox_events o
SET seq = n.rn
FROM (SELECT id, row_number() OVER (ORDER BY created_at, ctid) AS rn FROM outbox_events) n
WHERE n.id = o.id;
SELECT setval('outbox_events_seq_seq', COALESCE((SELECT max(seq) FROM outbox_events), 0) + 1, false);
ALTER TABLE outbox_events
  ALTER COLUMN seq SET DEFAULT nextval('outbox_events_seq_seq'),
  ALTER COLUMN seq SET NOT NULL;
ALTER SEQUENCE outbox_events_seq_seq OWNED BY outbox_events.seq;
-- 转发只读 pending 行并按 seq 取最早的，所以索引也只覆盖 pending。
-- The relay reads pending rows oldest first by seq, so the index covers pending rows only.
CREATE UNIQUE INDEX idx_outbox_pending_seq ON outbox_events (seq) WHERE status = 'pending';
COMMENT ON COLUMN outbox_events.seq IS '递增序号，转发按它排序（CI-D-002 (7)）';

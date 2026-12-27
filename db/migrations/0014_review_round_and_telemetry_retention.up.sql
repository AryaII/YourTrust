-- 0014_review_round_and_telemetry_retention.up.sql — 评审团记下自己属于第几轮定论和关闭时间（CI-B-021 (4)）；
-- 重新评审扫描用的部分索引（CI-B-021 (9)）；埋点保留天数（CI-D-013 (2)）。One new config row, no new table.
-- 这个评审团属于说法的第几轮定论（= 开团时 claims.verdict_seq）；旧数据为空
ALTER TABLE review_panels ADD COLUMN verdict_seq integer CHECK (verdict_seq IS NULL OR verdict_seq >= 0);
-- 评审团关闭的时间；进行中的评审团必须为空
ALTER TABLE review_panels ADD COLUMN closed_at timestamptz;
UPDATE review_panels SET closed_at = updated_at WHERE status = 'closed';
ALTER TABLE review_panels ADD CONSTRAINT ck_review_panels_closed_at CHECK (status = 'closed' OR closed_at IS NULL);
-- The reopen scan (C6) lists final claims by (due_at, id); the provisional half already has idx_claims_provisional_due.
CREATE INDEX idx_claims_final_due ON claims (due_at, id) WHERE verdict_state = 'final' AND status = 'normal';
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000093', 'telemetry.retain_days', '90'::jsonb, '埋点明细保留天数；超过的分区被删除，入库时早于这个天数的事件被丢弃');

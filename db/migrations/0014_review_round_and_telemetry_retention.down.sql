-- 0014_review_round_and_telemetry_retention.down.sql
DELETE FROM config_params WHERE key = 'telemetry.retain_days';
DROP INDEX idx_claims_final_due;
ALTER TABLE review_panels DROP CONSTRAINT ck_review_panels_closed_at;
ALTER TABLE review_panels DROP COLUMN closed_at;
ALTER TABLE review_panels DROP COLUMN verdict_seq;

-- 0013_arbitration_compensation_split.up.sql — 补偿金的分账记入业务表（CI-A-024）；删除不再使用的 arbitrations.ruling（CI-A-023 (2)）
-- The split of P-COMPENSATE (B14) is recorded in business tables, so that the reconciliation can rebuild every balance
-- without reading the ledger. No new table, no new config row.
-- 接单人分到的补偿；平台得到的 = compensation − compensation_taker − Σ arbitration_members.compensation（跨表，不在这里检查）
ALTER TABLE arbitrations ADD COLUMN compensation_taker bigint NOT NULL DEFAULT 0 CHECK (compensation_taker >= 0);
ALTER TABLE arbitrations ADD CONSTRAINT ck_arbitrations_comp_taker CHECK (compensation_taker <= compensation);
-- 这位仲裁员分到的补偿；已回避的成员恒为 0
ALTER TABLE arbitration_members ADD COLUMN compensation bigint NOT NULL DEFAULT 0 CHECK (compensation >= 0);
ALTER TABLE arbitration_members ADD CONSTRAINT ck_arbitration_members_comp CHECK (status = 'active' OR compensation = 0);
-- The ruling text was never defined or written: outcome, closed_by and the members' votes and reasons carry it.
ALTER TABLE arbitrations DROP COLUMN ruling;

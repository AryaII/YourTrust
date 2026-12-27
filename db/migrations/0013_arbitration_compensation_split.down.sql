-- 0013_arbitration_compensation_split.down.sql
ALTER TABLE arbitrations ADD COLUMN ruling text;
ALTER TABLE arbitration_members DROP CONSTRAINT ck_arbitration_members_comp;
ALTER TABLE arbitration_members DROP COLUMN compensation;
ALTER TABLE arbitrations DROP CONSTRAINT ck_arbitrations_comp_taker;
ALTER TABLE arbitrations DROP COLUMN compensation_taker;

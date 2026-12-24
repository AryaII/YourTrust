-- 0010_summary_references_report_evidence.down.sql — 撤销 0010：先删除针对证据的举报和工单，再恢复原约束
-- Reverts 0010: reports and tickets about evidence are deleted first, then the old constraints come back.
DELETE FROM reports WHERE target_type = 'evidence';
DELETE FROM tickets WHERE target_type = 'evidence';
ALTER TABLE tickets DROP CONSTRAINT tickets_target_type_check;
ALTER TABLE tickets ADD CONSTRAINT tickets_target_type_check CHECK (target_type IN ('claim','comment','bounty','user','ticket','certification','arbitration'));
ALTER TABLE reports DROP CONSTRAINT reports_target_type_check;
ALTER TABLE reports ADD CONSTRAINT reports_target_type_check CHECK (target_type IN ('claim','comment','bounty','user'));
ALTER TABLE ai_summary_tasks DROP COLUMN refs;

-- 0007_ai_tasks.down.sql — 撤销 0007
-- Reverts 0007. Restoring UNIQUE (bounty_id, seq) fails if two takers already submitted on one bounty: delete those rows first.
DELETE FROM config_params WHERE key = 'bounty.precheck_timeout_minutes';
DROP TABLE ai_summary_tasks;
ALTER TABLE bounty_submissions DROP CONSTRAINT uq_bounty_submissions;
ALTER TABLE bounty_submissions ADD CONSTRAINT uq_bounty_submissions UNIQUE (bounty_id, seq);
DROP INDEX uq_bounty_submissions_precheck_task;
ALTER TABLE bounty_submissions DROP COLUMN precheck_task_id;

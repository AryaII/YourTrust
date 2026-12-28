-- 0017_ai_verify_task.down.sql
ALTER TABLE review_panels DROP COLUMN dissent_upheld_at;
DELETE FROM users WHERE id = '0000000000000000000000YTA1';
DROP INDEX uq_bounties_ai_verify_task;
ALTER TABLE bounties DROP COLUMN ai_verify_task_id;

-- 0015_submission_ai_process.up.sql — UTrust AI 核实过程摘要（FR-BT-11）
-- What the AI verifier did for a submission (ai.verify_completed.payload.process): counts and reasons, never page text.
-- NULL for a human's submission. No new table, no new config row.
ALTER TABLE bounty_submissions ADD COLUMN ai_process jsonb CHECK (ai_process IS NULL OR jsonb_typeof(ai_process) = 'object');

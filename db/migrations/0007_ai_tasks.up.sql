-- 0007_ai_tasks.up.sql — AI 任务的归属和 AI 总结的存储；提交次数改为按接单人计（CI-A-013、CI-B-013）
-- Where AI tasks belong and where AI summaries are kept; submissions are counted per taker.

-- 1) 初审任务属于哪次提交：ai.task_failed 只带 task_id，服务端靠这一列找到悬赏（CI-A-013 (1)）
--    Which submission a pre-check task belongs to: ai.task_failed carries the task_id only.
ALTER TABLE bounty_submissions ADD COLUMN precheck_task_id char(26);
CREATE UNIQUE INDEX uq_bounty_submissions_precheck_task ON bounty_submissions (precheck_task_id) WHERE precheck_task_id IS NOT NULL;
COMMENT ON COLUMN bounty_submissions.precheck_task_id IS '该次提交最近一次初审任务的 task_id（由 ai-task-dispatcher 写入）';

-- 2) 提交次数按接单人计：重新开放（B8）后新接单人从第 1 次开始（CI-A-013 (2)）
--    seq is the n-th submission of this taker on this bounty; after a reopen (B8) the new taker starts at 1.
ALTER TABLE bounty_submissions DROP CONSTRAINT uq_bounty_submissions;
ALTER TABLE bounty_submissions ADD CONSTRAINT uq_bounty_submissions UNIQUE (bounty_id, taker_id, seq);

-- 3) AI 总结任务和结果：一行一个任务；某说法当前证据哈希的总结 = status='done' 且 evidence_hash 等于当前哈希的那一行（CI-B-013 (1)(5)）
--    One row per summary task. The summary of a claim for its current evidence hash is the 'done' row with that hash.
CREATE TABLE ai_summary_tasks (
  task_id        char(26) PRIMARY KEY,
  claim_id       char(26) NOT NULL REFERENCES claims(id),
  evidence_hash  char(64) NOT NULL CHECK (evidence_hash ~ '^[0-9a-f]{64}$'),
  status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done','failed')),
  summary        text,
  model          text,
  evidence_count integer CHECK (evidence_count IS NULL OR evidence_count >= 0),
  tokens_in      integer NOT NULL DEFAULT 0 CHECK (tokens_in >= 0),
  tokens_out     integer NOT NULL DEFAULT 0 CHECK (tokens_out >= 0),
  error_code     text,
  requested_at   timestamptz NOT NULL DEFAULT now(),
  finished_at    timestamptz,
  CONSTRAINT ck_ai_summary_tasks_done CHECK (status <> 'done' OR (summary IS NOT NULL AND model IS NOT NULL AND evidence_count IS NOT NULL AND finished_at IS NOT NULL))
);
-- 同一说法同一哈希只有一个未失败的任务：并发读者不会重复请求，也只存一个结果
-- One task that has not failed per (claim, hash): concurrent readers do not request twice and one result is stored.
CREATE UNIQUE INDEX uq_ai_summary_tasks_live ON ai_summary_tasks (claim_id, evidence_hash) WHERE status <> 'failed';
CREATE INDEX idx_ai_summary_tasks_claim ON ai_summary_tasks (claim_id, requested_at DESC);
COMMENT ON TABLE ai_summary_tasks IS 'AI 总结任务与结果（按说法和证据哈希）';

-- 4) 初审超时：停在 ai_precheck 超过这个分钟数就按 B9b 处理（CI-A-013 (3)）
--    A bounty that stays in ai_precheck longer than this is moved on by B9b.
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000091', 'bounty.precheck_timeout_minutes', '60'::jsonb, 'AI 初审最长等待分钟数，超过后跳过初审进入待验收（B9b）');

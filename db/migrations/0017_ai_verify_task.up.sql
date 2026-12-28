-- 0017_ai_verify_task.up.sql — AI 悬赏的核实任务、UTrust AI 用户、异议被支持的时间（CI-A-028、CI-B-026）
-- No new table, no new config row.

-- (1) The verify task dispatched for an AI bounty now (CI-A-028 (1)(4)(6)). The dispatcher writes it in the
--     transaction that writes ai.verify_requested; a result or a failure of any other task is ignored.
ALTER TABLE bounties ADD COLUMN ai_verify_task_id char(26);
CREATE UNIQUE INDEX uq_bounties_ai_verify_task ON bounties (ai_verify_task_id) WHERE ai_verify_task_id IS NOT NULL;
COMMENT ON COLUMN bounties.ai_verify_task_id IS 'AI 悬赏当前派出的核实任务的 task_id（由 ai-task-dispatcher 写入）；只接受这个任务的结果';

-- (2) UTrust AI: the one AI user production uses, with a fixed id (CI-A-028 (3), docs/conventions.md §1).
--     No password, no e-mail: nobody can sign in as it. Tests still create AI users of their own, so there is
--     no unique index on kind yet (docs/deferred.md row 44).
INSERT INTO users (id, nickname, kind) VALUES ('0000000000000000000000YTA1', 'UTrust AI', 'ai');

-- (3) When a review dissent was upheld (C9, CI-B-026 (1)): FlipVerdict writes it; NULL = not upheld.
ALTER TABLE review_panels ADD COLUMN dissent_upheld_at timestamptz;
COMMENT ON COLUMN review_panels.dissent_upheld_at IS '异议被仲裁支持、结论改为落单评审员一票的时间（C9）；NULL 表示没有';

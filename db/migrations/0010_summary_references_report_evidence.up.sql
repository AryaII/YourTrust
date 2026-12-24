-- 0010_summary_references_report_evidence.up.sql — AI 总结的引用；举报对象增加“证据”（CI-C-008 (9)、(4)）
-- Summary references ([n] -> evidence) and evidence as a report target. No new table, no new config row.
ALTER TABLE ai_summary_tasks ADD COLUMN refs jsonb NOT NULL DEFAULT '[]'::jsonb
  CHECK (jsonb_typeof(refs) = 'array' AND jsonb_array_length(refs) <= 20);
COMMENT ON COLUMN ai_summary_tasks.refs IS 'AI 总结里 [n] 标记对应的证据：[{"n":1,"evidence_id":"..."}]，已由服务端核对';

ALTER TABLE reports DROP CONSTRAINT reports_target_type_check;
ALTER TABLE reports ADD CONSTRAINT reports_target_type_check CHECK (target_type IN ('claim','comment','bounty','user','evidence'));
ALTER TABLE tickets DROP CONSTRAINT tickets_target_type_check;
ALTER TABLE tickets ADD CONSTRAINT tickets_target_type_check CHECK (target_type IN ('claim','comment','bounty','user','ticket','certification','arbitration','evidence'));

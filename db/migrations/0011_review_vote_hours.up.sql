-- 0011_review_vote_hours.up.sql — 评审员投票期限（CI-B-017 (4)）
-- A reviewer who has not voted within this many hours is marked recused and one replacement is drawn. One new config row, no new table.
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000092', 'review.vote_hours', '72'::jsonb, '评审员投票期限（小时）；到期未投票的评审员记为回避，并补派一人');

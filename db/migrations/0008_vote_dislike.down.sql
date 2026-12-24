-- 0008_vote_dislike.down.sql — 撤销 0008：先删除“不喜欢”的票，再恢复原约束
-- Reverts 0008: dislike votes are deleted first, then the old constraint comes back.
DELETE FROM votes WHERE kind = 'like' AND value = 'dislike';
ALTER TABLE votes DROP CONSTRAINT ck_votes_value;
ALTER TABLE votes ADD CONSTRAINT ck_votes_value CHECK (
  (kind = 'like' AND value = 'like') OR (kind = 'credibility' AND value IN ('credible','not_credible')));

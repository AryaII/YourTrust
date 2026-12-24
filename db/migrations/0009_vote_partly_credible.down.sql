-- 0009_vote_partly_credible.down.sql — 撤销 0009：先删除“部分可信”的票，再恢复 0008 的约束
-- Reverts 0009: partly_credible votes are deleted first, then the constraint of 0008 comes back.
DELETE FROM votes WHERE kind = 'credibility' AND value = 'partly_credible';
ALTER TABLE votes DROP CONSTRAINT ck_votes_value;
ALTER TABLE votes ADD CONSTRAINT ck_votes_value CHECK (
  (kind = 'like' AND value IN ('like','dislike')) OR (kind = 'credibility' AND value IN ('credible','not_credible')));

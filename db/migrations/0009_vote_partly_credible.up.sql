-- 0009_vote_partly_credible.up.sql — 可信度改为三档：可信、部分可信、不可信（CI-O-003）
-- The credibility kind gets a third value, partly_credible. One row per (claim, user, kind) as before.
ALTER TABLE votes DROP CONSTRAINT ck_votes_value;
ALTER TABLE votes ADD CONSTRAINT ck_votes_value CHECK (
  (kind = 'like' AND value IN ('like','dislike')) OR (kind = 'credibility' AND value IN ('credible','partly_credible','not_credible')));

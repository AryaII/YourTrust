-- 0008_vote_dislike.up.sql — 喜爱度增加“不喜欢”（CI-O-002）
-- The like kind gets a second value, dislike. One row per (claim, user, kind) as before: like and dislike replace each other.
ALTER TABLE votes DROP CONSTRAINT ck_votes_value;
ALTER TABLE votes ADD CONSTRAINT ck_votes_value CHECK (
  (kind = 'like' AND value IN ('like','dislike')) OR (kind = 'credibility' AND value IN ('credible','not_credible')));

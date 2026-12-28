-- 0018_arbitrations_requested_by_index.up.sql — 「我作为当事人的仲裁案件」和红点的数字用的索引（CI-A-029 (2)）
-- listMyArbitrations role=party and UserMe.pending_* look cases up by arbitrations.requested_by (the taker of a bounty
-- case, the dissenter of a review case). Without this index both scan the table, and the count runs on every /me.
-- No new table, no new config row.
CREATE INDEX idx_arbitrations_requested_by ON arbitrations (requested_by);

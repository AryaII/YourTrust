-- 0016_claims_creator_index.up.sql — 个人主页数「发起了多少说法」和「我发起的」列表用的索引（CI-B-025 (3)）
-- getUserProfile counts a user's claims and listMyClaims lists them: without this index both scan claims.
-- No new table, no new config row.
CREATE INDEX idx_claims_creator ON claims (creator_id, status, created_at DESC);

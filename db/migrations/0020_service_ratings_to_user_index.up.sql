-- 0020_service_ratings_to_user_index.up.sql — 个人主页的服务评分按被评人统计用的索引（CI-A-031 (4)）
-- PublicProfile.service_rating (bounty.ServiceRatingOf) reads service_ratings by to_user. The table had only the
-- unique constraint on (bounty_id, from_user), so the read scanned it. a1 brings the before-and-after numbers
-- (docs/conventions.md §15). No new table, no new config row.
CREATE INDEX idx_service_ratings_to_user ON service_ratings (to_user);

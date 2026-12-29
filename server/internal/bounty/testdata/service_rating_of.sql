-- service_rating_of.sql: migration 0020 (idx_service_ratings_to_user, CI-A-031 (4)) with and without the index, for
-- PublicProfile.service_rating: ServiceRatingTotals of queries/rating.sql (bounty.ServiceRatingOf), verbatim as a
-- prepared statement. One transaction that ends in ROLLBACK: the seed rows and the dropped index come back.
--   make perf-queries SCRIPTS=server/internal/bounty/testdata/service_rating_of.sql VARS="rows=100000"
-- Seed: :'rows' completed bounties over 5 000 users, each with its completion event (spread over the last 60 days, so
-- about one in eight is still inside the 7-day rating window) and the poster's rating of the taker; every second
-- bounty also has the taker's rating of the poster (the EXISTS branch). The user asked about (ZZRU…0001) receives
-- 2 × rows / 5 000 ratings (users with an odd number 2 ×, even 1 ×; 1.5 × on average).
-- Run ONLY on your own namespace's test database with nothing else running: DROP INDEX holds an ACCESS EXCLUSIVE
-- lock on service_ratings until the rollback.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
SELECT 'ZZRU' || lpad(g::text, 22, '0'), 'rateplan' || g, 'rateplan' || g || '@example.org', now(), now()
FROM generate_series(1, 5000) g;
INSERT INTO claims (id, title, domain, creator_id, created_at, updated_at)
VALUES ('ZZRC0000000000000000000001', '执行计划测试说法 互评', 'health', 'ZZRU0000000000000000000001', now(), now());
INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold, hold_state,
                      acceptance_criteria, status, deadline, created_at, updated_at)
SELECT 'ZZRB' || lpad(g::text, 22, '0'), 'ZZRC0000000000000000000001',
       'ZZRU' || lpad((g % 5000 + 1)::text, 22, '0'), 'ZZRU' || lpad(((g + 1) % 5000 + 1)::text, 22, '0'),
       'human', 10, 1, 2, 'released', '执行计划测试的验收标准文本', 'completed',
       now() - interval '61 days', now() - interval '62 days', now()
FROM generate_series(1, :'rows'::int) g;
INSERT INTO bounty_events (id, bounty_id, from_status, to_status, actor_type, reason, created_at)
SELECT 'ZZRE' || lpad(g::text, 22, '0'), 'ZZRB' || lpad(g::text, 22, '0'), 'pending_acceptance', 'completed',
       'system', 'accepted', now() - make_interval(mins => (g * 37) % 86400)
FROM generate_series(1, :'rows'::int) g;
INSERT INTO service_ratings (id, bounty_id, from_user, to_user, stars, created_at, updated_at)
SELECT 'ZZRP' || lpad(g::text, 22, '0'), 'ZZRB' || lpad(g::text, 22, '0'),
       'ZZRU' || lpad((g % 5000 + 1)::text, 22, '0'), 'ZZRU' || lpad(((g + 1) % 5000 + 1)::text, 22, '0'),
       g % 5 + 1, now(), now()
FROM generate_series(1, :'rows'::int) g;
INSERT INTO service_ratings (id, bounty_id, from_user, to_user, stars, created_at, updated_at)
SELECT 'ZZRT' || lpad(g::text, 22, '0'), 'ZZRB' || lpad(g::text, 22, '0'),
       'ZZRU' || lpad(((g + 1) % 5000 + 1)::text, 22, '0'), 'ZZRU' || lpad((g % 5000 + 1)::text, 22, '0'),
       (g + 2) % 5 + 1, now(), now()
FROM generate_series(2, :'rows'::int, 2) g;
ANALYZE users;
ANALYZE bounties;
ANALYZE bounty_events;
ANALYZE service_ratings;
PREPARE totals(bpchar, timestamptz) AS
SELECT count(*)::bigint AS n, COALESCE(sum(r.stars), 0)::bigint AS stars
FROM service_ratings r
JOIN bounty_events e ON e.bounty_id = r.bounty_id AND e.to_status = 'completed'
WHERE r.to_user = $1
  AND (e.created_at <= $2::timestamptz
       OR EXISTS (SELECT 1 FROM service_ratings x WHERE x.bounty_id = r.bounty_id AND x.from_user = r.to_user));

-- perf: after
\echo ===== AFTER (with idx_service_ratings_to_user)
-- perf: query service_rating_of
EXECUTE totals('ZZRU0000000000000000000001', now() - interval '7 days');

-- perf: before
\echo ===== BEFORE (idx_service_ratings_to_user dropped in this transaction, as before migration 0020)
DROP INDEX idx_service_ratings_to_user;
-- perf: query service_rating_of
EXECUTE totals('ZZRU0000000000000000000001', now() - interval '7 days');
ROLLBACK;

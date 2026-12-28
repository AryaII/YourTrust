-- explain_my_claims.sql: the EXPLAIN behind CI-B-025 (3) for getUserProfile's claims_count (AuthorCounts in
-- queries/profile.sql) and listMyClaims (ListMyClaims, CountMyClaims), with idx_claims_creator (migration 0016) and
-- without it. Everything happens in one transaction that ends in ROLLBACK: the seeded users and claims and the dropped
-- index all come back.
-- Run ONLY on your own namespace database, with no tests or other traffic running: DROP INDEX holds an ACCESS
-- EXCLUSIVE lock on claims until the ROLLBACK. Rolled-back rows stay as dead tuples until autovacuum.
--   psql "$YT_TEST_PG_DSN" -X -q -f server/internal/claim/testdata/explain_my_claims.sql
-- Seed: 5 000 authors with 20 claims each (100 000 claims, two of each author's 20 folded); the author asked about is ZZMU…0001.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
SELECT 'ZZMU' || lpad(g::text, 22, '0'), 'plan' || g, 'plan' || g || '@example.org', now(), now()
FROM generate_series(1, 5000) g;
INSERT INTO claims (id, title, domain, creator_id, status, created_at, updated_at)
SELECT 'ZZMC' || lpad(g::text, 22, '0'), '执行计划测试说法 ' || g, 'health',
       'ZZMU' || lpad((g % 5000 + 1)::text, 22, '0'), CASE WHEN (g - 1) % 50000 < 5000 THEN 'folded' ELSE 'normal' END,
       now() - make_interval(mins => g), now()
FROM generate_series(1, 100000) g;
ANALYZE users;
ANALYZE claims;
SELECT count(*) AS claims FROM claims;

\echo '== with idx_claims_creator =='
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM claims c WHERE c.creator_id = 'ZZMU0000000000000000000001' AND c.status = 'normal';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE creator_id = 'ZZMU0000000000000000000001' AND status IN ('normal', 'folded')
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET 0;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM claims WHERE creator_id = 'ZZMU0000000000000000000001' AND status IN ('normal', 'folded');

\echo '== without idx_claims_creator (as before migration 0016) =='
DROP INDEX idx_claims_creator;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM claims c WHERE c.creator_id = 'ZZMU0000000000000000000001' AND c.status = 'normal';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE creator_id = 'ZZMU0000000000000000000001' AND status IN ('normal', 'folded')
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET 0;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM claims WHERE creator_id = 'ZZMU0000000000000000000001' AND status IN ('normal', 'folded');
ROLLBACK;

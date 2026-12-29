-- explain_similar_claims.sql: the lookup miss (lookupClaims' similar step, FR-PL-1) before and after CI-D-017 (4).
-- Before: SimilarClaims joined its matches back to claims for the columns, and the planner did that join as a hash join
-- over a sequential scan of every claim (one seq_scan of claims per lookup miss). After: the matching rows carry their
-- columns from the trigram scan itself, so claims is read only through idx_claims_title_trgm.
-- Everything happens in one transaction that ends in ROLLBACK (make perf-queries owns it; psql -f runs it as well).
-- Run ONLY on your own namespace database, with no tests or other traffic running.
--   YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_claims.sql" VARS="rows=100000"
--   psql "$YT_TEST_PG_DSN" -X -q -v rows=100000 -f server/internal/claim/testdata/explain_similar_claims.sql
-- Seed: :'rows' normal claims whose titles are the perf seed's (perf/config.json seed.search_terms, five sentences each:
-- 40 topics), so a lookup of one topic matches rows/40 claims, as the load scenario's lookup miss does; and the page
-- title of a miss that matches nothing.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
VALUES ('ZZSU0000000000000000000001', 'simplan1', 'simplan1@example.org', now(), now());
CREATE TEMP TABLE seed_user ON COMMIT DROP AS SELECT 'ZZSU0000000000000000000001'::bpchar AS id;
INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
SELECT 'ZZSC' || lpad(g::text, 22, '0'),
       '[测] ' || g || ' 号：网传' || (ARRAY['自来水', '疫苗', '地铁', '高考', '退休金', '台风', '外卖', '芯片'])[g % 8 + 1]
         || (ARRAY['价格明天起上涨三成', '将在下个月全面停运', '相关政策今年起全部取消', '统计数据被人为修改过',
                   '被检出含有有害物质'])[(g / 8) % 5 + 1],
       'health', (SELECT id FROM seed_user), g % 997, now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
ANALYZE claims;
SELECT set_config('pg_trgm.similarity_threshold', '0.3', true);
-- SimilarClaims as it was before (the join back to claims).
PREPARE sim_old(bigint, text[], bigint) AS
SELECT c.id, c.title, c.domain::text AS domain, c.status, c.verdict_state, c.verdict, c.vote_count, c.evidence_count,
       c.comment_count, c.hot_score, c.last_activity_at, c.created_at, m.sim::float8 AS similarity,
       (m.ord <= $1::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, similarity(t.title, p.txt) AS sim, p.ord
  FROM unnest($2::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
  ) t
  ORDER BY t.id, similarity(t.title, p.txt) DESC, p.ord
) m
JOIN claims c ON c.id = m.id
ORDER BY m.sim DESC, c.hot_score DESC, c.created_at DESC, c.id DESC
LIMIT $3;
-- SimilarClaims now (queries/claim.sql), verbatim.
PREPARE sim_new(bigint, text[], bigint) AS
SELECT m.id, m.title, m.domain, m.status, m.verdict_state, m.verdict, m.vote_count, m.evidence_count,
       m.comment_count, m.hot_score, m.last_activity_at, m.created_at, m.sim::float8 AS similarity,
       (m.ord <= $1::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, t.title, t.domain, t.status, t.verdict_state, t.verdict, t.vote_count,
         t.evidence_count, t.comment_count, t.hot_score, t.last_activity_at, t.created_at,
         similarity(t.title, p.txt) AS sim, p.ord
  FROM unnest($2::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title, cl.domain::text AS domain, cl.status, cl.verdict_state, cl.verdict, cl.vote_count,
           cl.evidence_count, cl.comment_count, cl.hot_score, cl.last_activity_at, cl.created_at
    FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
  ) t
  ORDER BY t.id, similarity(t.title, p.txt) DESC, p.ord
) m
ORDER BY m.sim DESC, m.hot_score DESC, m.created_at DESC, m.id DESC
LIMIT $3;
-- perf: after
-- perf: query miss_similar
EXECUTE sim_new(1, ARRAY['网传台风将在下个月全面停运'], 5);
-- perf: query miss_nothing
EXECUTE sim_new(1, ARRAY['一则与任何说法都无关的页面标题'], 5);
-- perf: before
-- perf: query miss_similar
EXECUTE sim_old(1, ARRAY['网传台风将在下个月全面停运'], 5);
-- perf: query miss_nothing
EXECUTE sim_old(1, ARRAY['一则与任何说法都无关的页面标题'], 5);
ROLLBACK;

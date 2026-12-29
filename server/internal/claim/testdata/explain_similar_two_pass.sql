-- explain_similar_two_pass.sql: the similar step of a lookup miss (SimilarClaims, FR-PL-1) at 100 000 claims, the
-- route NFR-PERF still misses (perf/README.md, "What 100 000 claims show"). Before: one pass at the configured
-- threshold (0.3), the statement of main at a3ee0cd verbatim. After: the statement of queries/claim.sql (each chunk
-- keeps its first lim rows before the merge) run first at 0.5 (similarFirstPass in lookup.go) and, only when that
-- gives fewer than lim rows, again at 0.3. The answer is the same (TestFR_PL_1_SimilarTwoPassSameAnswer).
-- A miss whose first pass is short costs both passes: add the "_first_pass" row to the "after" of miss_nothing and
-- miss_weak.
-- Everything happens in one transaction that ends in ROLLBACK (make perf-queries owns it; psql -f runs it as well).
-- Run ONLY on your own namespace database, with no tests or other traffic running.
--   YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_two_pass.sql" VARS="rows=100000"
--   psql "$YT_TEST_PG_DSN" -X -q -v rows=100000 -f server/internal/claim/testdata/explain_similar_two_pass.sql
-- Seed: :'rows' normal claims whose titles are the perf seed's (perf/config.json seed.search_terms: 8 topics x 5
-- predicates), so the page title of one topic and predicate is the same sentence as rows/40 claims (about 0.58) and
-- shares the predicate with rows/5 (about 0.35 to 0.4), as the load scenario's lookup miss does (miss_similar); a
-- title that matches nothing (miss_nothing); and a topic that is in no claim with a common predicate, so rows/5 claims
-- match it weakly and none strongly (miss_weak: the worst case of the two passes).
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
-- SimilarClaims of main at a3ee0cd (one pass; the merge sorts every match), verbatim.
PREPARE sim_old(bigint, text[], bigint) AS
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
-- SimilarClaims now (queries/claim.sql), verbatim.
PREPARE sim_new(bigint, text[], bigint) AS
SELECT m.id, m.title, m.domain, m.status, m.verdict_state, m.verdict, m.vote_count, m.evidence_count,
       m.comment_count, m.hot_score, m.last_activity_at, m.created_at, m.sim::float8 AS similarity,
       (m.ord <= $1::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, t.title, t.domain, t.status, t.verdict_state, t.verdict, t.vote_count,
         t.evidence_count, t.comment_count, t.hot_score, t.last_activity_at, t.created_at, t.sim, p.ord
  FROM unnest($2::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title, cl.domain::text AS domain, cl.status, cl.verdict_state, cl.verdict, cl.vote_count,
           cl.evidence_count, cl.comment_count, cl.hot_score, cl.last_activity_at, cl.created_at,
           similarity(cl.title, p.txt) AS sim
    FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
    ORDER BY sim DESC, cl.hot_score DESC, cl.created_at DESC, cl.id DESC
    LIMIT $3
  ) t
  ORDER BY t.id, t.sim DESC, p.ord
) m
ORDER BY m.sim DESC, m.hot_score DESC, m.created_at DESC, m.id DESC
LIMIT $3;
-- perf: after
SELECT set_config('pg_trgm.similarity_threshold', '0.5', true);
-- perf: query miss_similar
EXECUTE sim_new(1, ARRAY['网传台风将在下个月全面停运'], 5);
-- perf: query miss_nothing_first_pass
EXECUTE sim_new(1, ARRAY['一则与任何说法都无关的页面标题'], 5);
-- perf: query miss_weak_first_pass
EXECUTE sim_new(1, ARRAY['网传核电站将在下个月全面停运'], 5);
SELECT set_config('pg_trgm.similarity_threshold', '0.3', true);
-- perf: query miss_nothing
EXECUTE sim_new(1, ARRAY['一则与任何说法都无关的页面标题'], 5);
-- perf: query miss_weak
EXECUTE sim_new(1, ARRAY['网传核电站将在下个月全面停运'], 5);
-- perf: before
SELECT set_config('pg_trgm.similarity_threshold', '0.3', true);
-- perf: query miss_similar
EXECUTE sim_old(1, ARRAY['网传台风将在下个月全面停运'], 5);
-- perf: query miss_nothing
EXECUTE sim_old(1, ARRAY['一则与任何说法都无关的页面标题'], 5);
-- perf: query miss_weak
EXECUTE sim_old(1, ARRAY['网传核电站将在下个月全面停运'], 5);
ROLLBACK;

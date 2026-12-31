-- explain_search_claims.sql: the PostgreSQL fallback of searchClaims (E36, PGSearcher) before and after CI-O-016.
-- Before: SearchClaims read one page and CountSearchClaims counted the matches: two statements, and for a keyword of
-- two Chinese characters each one is a scan of every claim (such a keyword has no trigram, so `ILIKE '%疫苗%'`
-- cannot use idx_claims_title_trgm). After: SearchClaims carries the count as count(*) OVER (): one scan per request
-- (CountSearchClaims only for a page beyond the last match, not measured here).
-- Everything happens in one transaction that ends in ROLLBACK (make perf-queries owns it; psql -f runs it as well).
-- Run ONLY on your own namespace database, with no tests or other traffic running.
--   YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_search_claims.sql" VARS="rows=100000"
--   psql "$YT_TEST_PG_DSN" -X -q -v rows=100000 -f server/internal/claim/testdata/explain_search_claims.sql
-- Seed: :'rows' normal claims with the perf seed's titles (perf/config.json seed.search_terms: 8 words, six of them
-- two characters long, five sentences each), so a common word matches rows/8 claims; and 5 claims with a rare word.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
VALUES ('ZZSU0000000000000000000002', 'srchplan1', 'srchplan1@example.org', now(), now());
INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
SELECT 'ZZSS' || lpad(g::text, 22, '0'),
       '[测] ' || g || ' 号：网传' || (ARRAY['自来水', '疫苗', '地铁', '高考', '退休金', '台风', '外卖', '芯片'])[g % 8 + 1]
         || (ARRAY['价格明天起上涨三成', '将在下个月全面停运', '相关政策今年起全部取消', '统计数据被人为修改过',
                   '被检出含有有害物质'])[(g / 8) % 5 + 1],
       'health', 'ZZSU0000000000000000000002', g % 997, now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
SELECT 'ZZSR' || lpad(g::text, 22, '0'), '网传某地核电站' || g || '号机组泄漏', 'health', 'ZZSU0000000000000000000002', g,
       now(), now()
FROM generate_series(1, 5) g;
ANALYZE claims;
SELECT set_config('pg_trgm.similarity_threshold', '0.3', true);
-- SearchClaims as it was before (queries/claim.sql before CI-O-016), verbatim.
PREPARE page_old(text, text[], text, text, int, int) AS
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE status = 'normal'
  AND ($1::text IS NULL OR domain::text = $1::text)
  AND ($2::text[] IS NULL OR verdict_state = ANY($2::text[]))
  AND (title ILIKE '%' || $3::text || '%' OR title % $4::text)
ORDER BY (title ILIKE '%' || $3::text || '%') DESC, similarity(title, $4::text) DESC, hot_score DESC,
         created_at DESC, id DESC
LIMIT $6 OFFSET $5;
-- CountSearchClaims (unchanged), verbatim.
PREPARE count_old(text, text[], text, text) AS
SELECT count(*)
FROM claims
WHERE status = 'normal'
  AND ($1::text IS NULL OR domain::text = $1::text)
  AND ($2::text[] IS NULL OR verdict_state = ANY($2::text[]))
  AND (title ILIKE '%' || $3::text || '%' OR title % $4::text);
-- SearchClaims now (queries/claim.sql), verbatim.
PREPARE page_new(text, text[], text, text, int, int) AS
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at, count(*) OVER () AS total
FROM claims
WHERE status = 'normal'
  AND ($1::text IS NULL OR domain::text = $1::text)
  AND ($2::text[] IS NULL OR verdict_state = ANY($2::text[]))
  AND (title ILIKE '%' || $3::text || '%' OR title % $4::text)
ORDER BY (title ILIKE '%' || $3::text || '%') DESC, similarity(title, $4::text) DESC, hot_score DESC,
         created_at DESC, id DESC
LIMIT $6 OFFSET $5;
-- perf: after
-- perf: query two_chars_page
EXECUTE page_new(NULL, NULL, '疫苗', '疫苗', 0, 20);
-- perf: query three_chars_page
EXECUTE page_new(NULL, NULL, '自来水', '自来水', 0, 20);
-- perf: query rare_page
EXECUTE page_new(NULL, NULL, '核电站', '核电站', 0, 20);
-- perf: before
-- perf: query two_chars_page
EXECUTE page_old(NULL, NULL, '疫苗', '疫苗', 0, 20);
-- perf: query two_chars_count
EXECUTE count_old(NULL, NULL, '疫苗', '疫苗');
-- perf: query three_chars_page
EXECUTE page_old(NULL, NULL, '自来水', '自来水', 0, 20);
-- perf: query three_chars_count
EXECUTE count_old(NULL, NULL, '自来水', '自来水');
-- perf: query rare_page
EXECUTE page_old(NULL, NULL, '核电站', '核电站', 0, 20);
-- perf: query rare_count
EXECUTE count_old(NULL, NULL, '核电站', '核电站');
ROLLBACK;

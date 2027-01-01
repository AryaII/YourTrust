-- explain_similar_large_seed.sql: the similar step of a lookup miss (SimilarClaims, FR-PL-1) on the owner's large
-- seed shape (S1 rerun of 2027-01-01: SimilarClaims 17 645 calls at 190.6 ms on average, the pool full).
-- Titles exactly as server/cmd/worker/seed_perf_large.go writes them: "[压测] L000123 号：网传<place><term><suffix>",
-- 10 places x 8 terms x 5 suffixes = 400 topics, 250 claims each; the miss's page title is one topic (perf/lib.js
-- lookupClaims/miss), so Chunks gives one title chunk. Thresholds: the first pass at 0.5 (similarFirstPass), then the
-- configured 0.3 (config_params lookup.similarity_threshold) only when the first gives fewer than 5.
-- Everything happens in one transaction that ends in ROLLBACK (make perf-queries owns it; psql -f runs it as well).
-- Run ONLY on your own namespace database, with no tests or other traffic running.
--   YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_similar_large_seed.sql" VARS="rows=100000"
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
VALUES ('ZZLU0000000000000000000001', 'simlarge1', 'simlarge1@example.org', now(), now());
INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
SELECT 'ZZLC' || lpad(g::text, 22, '0'),
       '[压测] L' || lpad(g::text, 6, '0') || ' 号：网传'
         || (ARRAY['北京', '上海', '广州', '深圳', '成都', '杭州', '武汉', '西安', '南京', '重庆'])[(g / 8) % 10 + 1]
         || (ARRAY['自来水', '疫苗', '地铁', '高考', '退休金', '台风', '外卖', '芯片'])[g % 8 + 1]
         || (ARRAY['价格明天起上涨三成', '被检出含有有害物质', '将在下个月全面停运', '相关政策今年起全部取消',
                   '统计数据被人为修改过'])[(g / 80) % 5 + 1],
       'health', 'ZZLU0000000000000000000001', g % 997, now() - make_interval(hours => g % 2160), now()
FROM generate_series(0, :'rows'::int - 1) g;
ANALYZE claims;
-- SimilarClaims (queries/claim.sql), verbatim.
PREPARE sim(bigint, text[], bigint) AS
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
-- A news page about one topic: its title with a site name and a 500-character snippet, cut by lookup.Chunks into
-- 3 title chunks and 10 snippet chunks (printed by lookup.Chunks for this text; two sentences repeat seed phrases), written out in both queries below.
-- perf: after
SELECT set_config('pg_trgm.similarity_threshold', '0.5', true);
-- perf: query s1_miss_first_pass
EXECUTE sim(1, ARRAY['网传北京疫苗价格明天起上涨三成'], 5);
-- perf: query page_13_chunks_first_pass
EXECUTE sim(3, ARRAY['网传北京疫苗价格明天起上涨三成 - 城市晚报', '网传北京疫苗价格明天起上涨三成', '城市晚报',
  '近日，一则关于北京疫苗价格明天起上涨三成的消息在社交平台广泛传播', '记者联系了市卫生健康委员会，工作人员表示目前没有接到任何调价通知',
  '多家社区卫生服务中心也表示价格保持不变', '有网友称消息来自一份内部文件的截图，但截图中的文号与公开文件不符',
  '专家提醒，疫苗价格调整需要经过严格的审批程序并提前向社会公布', '此前网传上海地铁将在下个月全面停运，后经证实为谣言',
  '市民如有疑问可拨打热线咨询', '相关部门表示将依法追究造谣者责任', '请广大市民以官方发布的信息为准，不信谣不传谣',
  '本报将持续关注此事进展']::text[], 5);
SELECT set_config('pg_trgm.similarity_threshold', '0.3', true);
-- perf: query s1_miss_at_0_3
EXECUTE sim(1, ARRAY['网传北京疫苗价格明天起上涨三成'], 5);
-- perf: query page_13_chunks_at_0_3
EXECUTE sim(3, ARRAY['网传北京疫苗价格明天起上涨三成 - 城市晚报', '网传北京疫苗价格明天起上涨三成', '城市晚报',
  '近日，一则关于北京疫苗价格明天起上涨三成的消息在社交平台广泛传播', '记者联系了市卫生健康委员会，工作人员表示目前没有接到任何调价通知',
  '多家社区卫生服务中心也表示价格保持不变', '有网友称消息来自一份内部文件的截图，但截图中的文号与公开文件不符',
  '专家提醒，疫苗价格调整需要经过严格的审批程序并提前向社会公布', '此前网传上海地铁将在下个月全面停运，后经证实为谣言',
  '市民如有疑问可拨打热线咨询', '相关部门表示将依法追究造谣者责任', '请广大市民以官方发布的信息为准，不信谣不传谣',
  '本报将持续关注此事进展']::text[], 5);
ROLLBACK;

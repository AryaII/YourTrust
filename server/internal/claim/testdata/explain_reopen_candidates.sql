-- explain_reopen_candidates.sql: the EXPLAIN behind CI-B-021 (9) for the reopen scan (claim.ReopenCandidates), as in
-- README.md: the single query with an OR (as it was before the split) and the two halves now in queries/claim.sql
-- (ReopenProvisional, ReopenFinal), with idx_claims_final_due (migration 0014) and without it. Everything happens in
-- one transaction that ends in ROLLBACK: the seeded claims and evidence and the dropped index all come back.
-- Run ONLY on your own namespace database, with no tests or other traffic running: DROP INDEX holds an ACCESS
-- EXCLUSIVE lock on claims until the ROLLBACK. Rolled-back rows stay as dead tuples until autovacuum.
--   YT_ENV=dev make perf-queries SCRIPTS="server/internal/claim/testdata/explain_reopen_candidates.sql"
--   psql "$YT_TEST_PG_DSN" -X -q -f server/internal/claim/testdata/explain_reopen_candidates.sql   (runs the statements, no plans)
-- Markers for make perf-queries (perf/README.md, CI-D-017 (1)): "-- perf: after" and "-- perf: before" open the two
-- states, "-- perf: query <name>" names the next measured statement; the tool adds its own EXPLAIN. "prov_first" and
-- "fin_later" are measured with the index only (the before side shows "—").
-- Seed: 50 000 final claims (due_at over the last ~35 days, two items each before the cut-off), 500 of them with one
-- item after it (the candidates), 2 000 provisional claims in their observation (two items each, 100 with a third
-- inside the window), 5 000 claims without a verdict.
BEGIN;
CREATE TEMP TABLE seed_user ON COMMIT DROP AS SELECT id FROM users ORDER BY id LIMIT 1;
INSERT INTO claims (id, title, domain, creator_id, verdict, verdict_state, due_at, created_at, updated_at)
SELECT 'ZZRC' || lpad(g::text, 22, '0'), '执行计划测试说法 ' || g, 'health', (SELECT id FROM seed_user),
       CASE WHEN g <= 52000 THEN 'supported' END,
       CASE WHEN g <= 50000 THEN 'final' WHEN g <= 52000 THEN 'provisional' ELSE 'no_verdict' END,
       CASE WHEN g <= 50000 THEN now() - make_interval(mins => g) WHEN g <= 52000 THEN now() + interval '24 hours' END,
       now() - interval '60 days', now() - interval '60 days'
FROM generate_series(1, 57000) g;
INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
SELECT 'ZZRE' || lpad((g * 2 + k)::text, 22, '0'), 'ZZRC' || lpad(g::text, 22, '0'), (SELECT id FROM seed_user),
       'support', '执行计划测试证据', 'https://example.org/explain/' || g || '/' || k,
       now() - interval '50 days', now() - interval '50 days'
FROM generate_series(1, 57000) g, generate_series(0, 1) k;
INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
SELECT 'ZZRN' || lpad(g::text, 22, '0'), 'ZZRC' || lpad(g::text, 22, '0'), (SELECT id FROM seed_user),
       'refute', '执行计划测试新证据', 'https://example.org/explain/new/' || g,
       CASE WHEN g <= 50000 THEN now() - make_interval(mins => g) + interval '30 seconds' ELSE now() - interval '1 hour' END,
       now()
FROM generate_series(1, 57000) g WHERE (g <= 50000 AND g % 100 = 0) OR (g > 50000 AND g <= 52000 AND g % 20 = 0);
ANALYZE claims;
ANALYZE evidences;
SELECT count(*) AS claims, count(*) FILTER (WHERE verdict_state = 'final') AS final FROM claims;
-- The single query, as ReopenCandidates was before the split.
PREPARE single(int, timestamptz, timestamptz, bpchar, int) AS
SELECT c.id, c.due_at::timestamptz AS due_at
FROM claims c
WHERE c.status = 'normal' AND c.due_at IS NOT NULL
  AND ((c.verdict_state = 'provisional' AND EXISTS (
          SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active'
            AND e.created_at > c.due_at - make_interval(hours => $1::integer)
            AND e.created_at <= c.due_at AND e.created_at <= $2::timestamptz))
    OR (c.verdict_state = 'final' AND EXISTS (
          SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active' AND e.created_at > c.due_at
            AND e.created_at <= $2::timestamptz)))
  AND ($3::timestamptz IS NULL OR (c.due_at, c.id) > ($3::timestamptz, $4::bpchar))
ORDER BY c.due_at, c.id
LIMIT $5;
-- The two halves, ReopenProvisional and ReopenFinal verbatim.
PREPARE prov(int, timestamptz, timestamptz, bpchar, int) AS
SELECT c.id, c.due_at::timestamptz AS due_at
FROM claims c
WHERE c.verdict_state = 'provisional' AND c.status = 'normal' AND c.due_at IS NOT NULL
  AND EXISTS (SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active'
                AND e.created_at > c.due_at - make_interval(hours => $1::integer)
                AND e.created_at <= c.due_at AND e.created_at <= $2::timestamptz)
  AND ($3::timestamptz IS NULL OR (c.due_at, c.id) > ($3::timestamptz, $4::bpchar))
ORDER BY c.due_at, c.id
LIMIT $5;
PREPARE fin(timestamptz, timestamptz, bpchar, int) AS
SELECT c.id, c.due_at::timestamptz AS due_at
FROM claims c
WHERE c.verdict_state = 'final' AND c.status = 'normal' AND c.due_at IS NOT NULL
  AND EXISTS (SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active' AND e.created_at > c.due_at
                AND e.created_at <= $1::timestamptz)
  AND ($2::timestamptz IS NULL OR (c.due_at, c.id) > ($2::timestamptz, $3::bpchar))
ORDER BY c.due_at, c.id
LIMIT $4;
-- perf: after
\echo ===== WITH idx_claims_final_due — single query, first page
-- perf: query single_first
EXECUTE single(48, now(), NULL, NULL, 100);
\echo ===== WITH idx_claims_final_due — single query, a later page (cursor 10 days back)
-- perf: query single_later
EXECUTE single(48, now(), now() - interval '10 days', 'ZZRC0000000000000000000000', 100);
\echo ===== WITH idx_claims_final_due — provisional half, first page
-- perf: query prov_first
EXECUTE prov(48, now(), NULL, NULL, 100);
\echo ===== WITH idx_claims_final_due — final half, first page
-- perf: query fin_first
EXECUTE fin(now(), NULL, NULL, 100);
\echo ===== WITH idx_claims_final_due — final half, a later page (cursor 10 days back)
-- perf: query fin_later
EXECUTE fin(now(), now() - interval '10 days', 'ZZRC0000000000000000000000', 100);
-- perf: before
DROP INDEX idx_claims_final_due;
\echo ===== WITHOUT idx_claims_final_due (dropped in this transaction) — single query, first page
-- perf: query single_first
EXECUTE single(48, now(), NULL, NULL, 100);
\echo ===== WITHOUT idx_claims_final_due — single query, a later page (cursor 10 days back)
-- perf: query single_later
EXECUTE single(48, now(), now() - interval '10 days', 'ZZRC0000000000000000000000', 100);
\echo ===== WITHOUT idx_claims_final_due — final half, first page
-- perf: query fin_first
EXECUTE fin(now(), NULL, NULL, 100);
ROLLBACK;

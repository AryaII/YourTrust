-- claim_ids_of_batch.sql: the titles of a page of saved bounties (listFavourites, CI-B-027). Before: one
-- bounty.TakerOf per bounty row (GetBountyTaker, 50 statements for a full page of 50); after: one bounty.ClaimIDsOf
-- (BountyClaimIDs, `id = ANY(...)`), both of server/internal/bounty/queries/bounty.sql verbatim. The statements go
-- over the connection one by one, so the round trips are in the client time.
-- One transaction that ends in ROLLBACK: the seed rows come back.
--   make perf-queries SCRIPTS=perf/queries/claim_ids_of_batch.sql VARS="rows=50000"
-- Seed: :'rows' bounties (at least 4 850, so that the 50 ids exist) over 500 users and one claim; the page asks
-- for the 50 bounties ZZFB…(97 × i), i = 1..50.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
SELECT 'ZZFU' || lpad(g::text, 22, '0'), 'favplan' || g, 'favplan' || g || '@example.org', now(), now()
FROM generate_series(1, 500) g;
INSERT INTO claims (id, title, domain, creator_id, created_at, updated_at)
VALUES ('ZZFC0000000000000000000001', '执行计划测试说法 收藏', 'health', 'ZZFU0000000000000000000001', now(), now());
INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold, hold_state,
                      acceptance_criteria, status, deadline, created_at, updated_at)
SELECT 'ZZFB' || lpad(g::text, 22, '0'), 'ZZFC0000000000000000000001',
       'ZZFU' || lpad((g % 500 + 1)::text, 22, '0'), 'ZZFU' || lpad(((g + 1) % 500 + 1)::text, 22, '0'),
       'human', 10, 1, 2, 'held', '执行计划测试的验收标准文本', 'in_progress',
       now() + interval '1 day', now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
ANALYZE users;
ANALYZE bounties;
CREATE FUNCTION pg_temp.page_ids() RETURNS bpchar[] LANGUAGE sql IMMUTABLE AS $$ SELECT array_agg(('ZZFB' || lpad((i * 97)::text, 22, '0'))::bpchar) FROM generate_series(1, 50) i $$;
PREPARE taker_of(bpchar) AS
SELECT taker_id, claim_id FROM bounties WHERE id = $1;
PREPARE claim_ids_of(bpchar[]) AS
SELECT id, claim_id FROM bounties WHERE id = ANY($1::bpchar[]) ORDER BY id;

-- perf: after
\echo ===== AFTER: one bounty.ClaimIDsOf for the page
-- perf: query page_of_50_titles
EXECUTE claim_ids_of(pg_temp.page_ids());

-- perf: before
\echo ===== BEFORE: one bounty.TakerOf per row (50 statements)
-- perf: query page_of_50_titles repeat=50
EXECUTE taker_of('ZZFB' || lpad(({i} * 97)::text, 22, '0'));
ROLLBACK;

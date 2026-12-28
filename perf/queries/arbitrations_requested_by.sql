-- arbitrations_requested_by.sql: migration 0018 (idx_arbitrations_requested_by, CI-A-029 (2)) with and without the
-- index, for listMyArbitrations role=party (CountPartyCases, ListPartyCases) and the party half of UserMe's red dot
-- (CountPendingCases), all three of server/internal/arbitration/queries/arbitration.sql, verbatim as prepared statements.
-- One transaction that ends in ROLLBACK: the seed rows and the dropped index come back.
--   make perf-queries SCRIPTS=perf/queries/arbitrations_requested_by.sql VARS="rows=100000"
-- Seed: :'rows' bounty cases (closed) over 5 000 users; each user is the taker (requested_by) of rows/5 000 cases and
-- the poster of as many; the user asked about (ZZAU…0001) also has one case awaiting statements (pending).
-- Run ONLY on your own namespace's test database with nothing else running: DROP INDEX holds an ACCESS EXCLUSIVE
-- lock on arbitrations until the rollback.
BEGIN;
INSERT INTO users (id, nickname, email, created_at, updated_at)
SELECT 'ZZAU' || lpad(g::text, 22, '0'), 'arbplan' || g, 'arbplan' || g || '@example.org', now(), now()
FROM generate_series(1, 5000) g;
INSERT INTO claims (id, title, domain, creator_id, created_at, updated_at)
VALUES ('ZZAC0000000000000000000001', '执行计划测试说法 仲裁', 'health', 'ZZAU0000000000000000000001', now(), now());
INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold, hold_state,
                      acceptance_criteria, status, deadline, created_at, updated_at)
SELECT 'ZZAB' || lpad(g::text, 22, '0'), 'ZZAC0000000000000000000001',
       'ZZAU' || lpad((g % 5000 + 1)::text, 22, '0'), 'ZZAU' || lpad(((g + 1) % 5000 + 1)::text, 22, '0'),
       'human', 10, 1, 2, CASE WHEN g = 4999 THEN 'held' ELSE 'released' END, '执行计划测试的验收标准文本',
       CASE WHEN g = 4999 THEN 'arbitrating' ELSE 'completed' END,
       now() - interval '1 day', now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
INSERT INTO arbitrations (id, kind, bounty_id, requested_by, status, outcome, closed_by, compensation_hold, due_at,
                          created_at, updated_at)
SELECT 'ZZAA' || lpad(g::text, 22, '0'), 'bounty', 'ZZAB' || lpad(g::text, 22, '0'),
       'ZZAU' || lpad(((g + 1) % 5000 + 1)::text, 22, '0'),
       CASE WHEN g = 4999 THEN 'awaiting_statements' ELSE 'closed' END,
       CASE WHEN g = 4999 THEN NULL ELSE 'taker' END, CASE WHEN g = 4999 THEN NULL ELSE 'vote' END, 2,
       CASE WHEN g = 4999 THEN now() + interval '1 day' END,
       now() - make_interval(mins => g), now()
FROM generate_series(1, :'rows'::int) g;
ANALYZE users;
ANALYZE bounties;
ANALYZE arbitrations;
-- posted: what module bounty's ArbitratedPostedBy gives for the user (the arbitrated bounties they posted)
CREATE TEMP TABLE plan_posted ON COMMIT DROP AS
SELECT array_agg(id) AS ids FROM bounties WHERE poster_id = 'ZZAU0000000000000000000001' AND id LIKE 'ZZAB%';
-- EXECUTE takes no subquery as a parameter; a function call is an expression it takes
CREATE FUNCTION pg_temp.plan_posted() RETURNS bpchar[] LANGUAGE sql STABLE AS $$ SELECT ids FROM plan_posted $$;
PREPARE count_party(bpchar, bpchar[]) AS
SELECT count(*) FROM arbitrations a
WHERE a.requested_by = $1::char(26) OR a.bounty_id = ANY($2::bpchar[]);
PREPARE list_party(bpchar, bpchar[], timestamptz, int, int) AS
SELECT a.id, a.kind, a.bounty_id, a.claim_id, a.requested_by, a.status, a.due_at, a.created_at,
       ((a.status = 'awaiting_statements' AND a.due_at > $3::timestamptz
         AND NOT EXISTS (SELECT 1 FROM arbitration_statements s WHERE s.arbitration_id = a.id AND s.user_id = $1::char(26)))
        OR (a.status = 'mediating'
         AND EXISTS (SELECT 1 FROM arbitration_rounds r WHERE r.arbitration_id = a.id AND r.n = a.round
                     AND (CASE WHEN a.requested_by = $1::char(26) THEN r.taker_resp ELSE r.poster_resp END) IS NULL))
       )::boolean AS pending
FROM arbitrations a
WHERE a.requested_by = $1::char(26) OR a.bounty_id = ANY($2::bpchar[])
ORDER BY pending DESC, a.created_at DESC, a.id DESC
LIMIT $4 OFFSET $5;
PREPARE pending_party(bpchar, bpchar[], timestamptz) AS
SELECT (SELECT count(*) FROM arbitrations a
        WHERE (a.requested_by = $1::char(26) OR a.bounty_id = ANY($2::bpchar[]))
          AND ((a.status = 'awaiting_statements' AND a.due_at > $3::timestamptz
                AND NOT EXISTS (SELECT 1 FROM arbitration_statements s
                                WHERE s.arbitration_id = a.id AND s.user_id = $1::char(26)))
               OR (a.status = 'mediating'
                AND EXISTS (SELECT 1 FROM arbitration_rounds r WHERE r.arbitration_id = a.id AND r.n = a.round
                            AND (CASE WHEN a.requested_by = $1::char(26) THEN r.taker_resp ELSE r.poster_resp END) IS NULL))))::bigint
     AS as_party;

-- perf: after
\echo ===== AFTER (with idx_arbitrations_requested_by)
-- perf: query count_party
EXECUTE count_party('ZZAU0000000000000000000001', pg_temp.plan_posted());
-- perf: query list_party
EXECUTE list_party('ZZAU0000000000000000000001', pg_temp.plan_posted(), now(), 20, 0);
-- perf: query pending_party
EXECUTE pending_party('ZZAU0000000000000000000001', pg_temp.plan_posted(), now());

-- perf: before
\echo ===== BEFORE (idx_arbitrations_requested_by dropped in this transaction, as before migration 0018)
DROP INDEX idx_arbitrations_requested_by;
-- perf: query count_party
EXECUTE count_party('ZZAU0000000000000000000001', pg_temp.plan_posted());
-- perf: query list_party
EXECUTE list_party('ZZAU0000000000000000000001', pg_temp.plan_posted(), now(), 20, 0);
-- perf: query pending_party
EXECUTE pending_party('ZZAU0000000000000000000001', pg_temp.plan_posted(), now());
ROLLBACK;

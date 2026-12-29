-- explain_list_indexes.sql: the before/after measurement of migration 0012 (CI-A-021) for listBounties, as in README.md.
-- Run ONLY on your own namespace database, with no tests or other traffic running: DROP INDEX inside the transaction
-- holds an ACCESS EXCLUSIVE lock on bounties until the ROLLBACK at the end, which restores both indexes.
--   make perf-queries SCRIPTS=server/internal/bounty/testdata/explain_list_indexes.sql VARS="taker=<a taker_id with ended bounties>"
-- The markers are those of perf/README.md ("The smallest script it reads", CI-D-017 (1)); psql -f still runs the file
-- (psql "$YT_TEST_PG_DSN" -X -v taker=<id> -f …), printing rows instead of plans.
-- The two prepared statements are ListBountiesRewardDesc and ListBountiesNewest of queries/bounty.sql.
BEGIN;
PREPARE reward(text,text,bpchar,bpchar,bool,bpchar[],int,int) AS
SELECT id, claim_id, poster_id, mode, reward, status, deadline, min_reputation, created_at FROM bounties
WHERE ($1::text IS NULL OR status = $1::text) AND ($2::text IS NULL OR mode = $2::text)
  AND ($3::bpchar IS NULL OR poster_id = $3::bpchar) AND ($4::bpchar IS NULL OR taker_id = $4::bpchar)
  AND (NOT $5::bool OR claim_id = ANY($6::bpchar[]))
ORDER BY reward DESC, created_at DESC, id DESC LIMIT $7::int OFFSET $8::int;
PREPARE newest(text,text,bpchar,bpchar,bool,bpchar[],int,int) AS
SELECT id, claim_id, poster_id, mode, reward, status, deadline, min_reputation, created_at FROM bounties
WHERE ($1::text IS NULL OR status = $1::text) AND ($2::text IS NULL OR mode = $2::text)
  AND ($3::bpchar IS NULL OR poster_id = $3::bpchar) AND ($4::bpchar IS NULL OR taker_id = $4::bpchar)
  AND (NOT $5::bool OR claim_id = ANY($6::bpchar[]))
ORDER BY created_at DESC, id DESC LIMIT $7::int OFFSET $8::int;
-- perf: after
\echo ===== AFTER (0012 applied): sort=reward_desc, status=open
-- perf: query reward_open
EXECUTE reward('open',NULL,NULL,NULL,false,'{}',20,0);
\echo ===== AFTER (0012 applied): mine=taken, no status, sort=newest
-- perf: query taken_newest
EXECUTE newest(NULL,NULL,NULL,:'taker',false,'{}',20,0);
-- perf: before
DROP INDEX idx_bounties_list_reward;
DROP INDEX idx_bounties_taker;
\echo ===== BEFORE (0012 indexes dropped in this transaction): sort=reward_desc, status=open
-- perf: query reward_open
EXECUTE reward('open',NULL,NULL,NULL,false,'{}',20,0);
\echo ===== BEFORE (0012 indexes dropped in this transaction): mine=taken, no status, sort=newest
-- perf: query taken_newest
EXECUTE newest(NULL,NULL,NULL,:'taker',false,'{}',20,0);
ROLLBACK;

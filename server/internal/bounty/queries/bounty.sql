-- name: LockPosterPublish :exec
-- Serialises the publishes of one poster for the daily-limit count (E47). Transaction-scoped: released at commit
-- or rollback. Taken before any ledger account lock, so it cannot form a cycle with them.
SELECT pg_advisory_xact_lock(hashtextextended('bounty:publish:' || @poster_id::text, 0));

-- name: CountPublishedSince :one
-- Publishes of one poster in [since, until) (idx_bounties_poster).
SELECT count(*) FROM bounties
WHERE poster_id = @poster_id AND created_at >= @since::timestamptz AND created_at < @until::timestamptz;

-- name: InsertBounty :one
INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold, hold_state,
                      acceptance_criteria, min_reputation, status, deadline, created_at, updated_at)
VALUES (@id, @claim_id, @poster_id, @mode, @reward, @fee, @compensation_hold, @hold_state,
        @acceptance_criteria, @min_reputation, 'open', @deadline, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: InsertBountyEvent :one
INSERT INTO bounty_events (id, bounty_id, from_status, to_status, actor_type, actor_id, reason, note, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: LockBounty :one
-- Row lock for a transition: a concurrent transition of the same bounty waits here and then sees the new status, so
-- the loser gets ILLEGAL_STATE_TRANSITION instead of a bare version conflict. Taken before any ledger account lock.
SELECT * FROM bounties WHERE id = $1 FOR UPDATE;

-- name: TransitionBounty :one
-- docs/state-machines.md §0 rule 2: conditional on the status and version that were read; 0 rows → 409.
-- updated_at is set by the trg_bounties_touch trigger.
-- taker_id is passed through unchanged except by B2 (take), which sets it.
UPDATE bounties
SET status = @to_status, hold_state = @hold_state, taker_id = @taker_id, version = version + 1
WHERE id = @id AND status = @from_status AND version = @version
RETURNING *;

-- name: LockTakerTake :exec
-- Serialises the takes of one taker for the in-progress count (E51), so two takes racing on different bounties
-- cannot both see 2. Transaction-scoped. Taken after the bounty row lock and before nothing else: a take holds one
-- bounty row, so the two locks cannot form a cycle.
SELECT pg_advisory_xact_lock(hashtextextended('bounty:take:' || @taker_id::text, 0));

-- name: CountTakerUnfinished :one
-- Unfinished bounties of one taker (docs/state-machines.md B2, E51, CI-A-001): the statuses of the partial index
-- idx_bounties_taker_active.
SELECT count(*) FROM bounties
WHERE taker_id = @taker_id::bpchar
  AND status IN ('in_progress', 'ai_precheck', 'pending_acceptance', 'rejected', 'arbitrating');

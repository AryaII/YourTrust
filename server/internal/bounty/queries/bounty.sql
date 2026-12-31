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
-- taker_id is passed through unchanged except by B2 (take), which sets it. due_at, reject_reason, result_public_at
-- and ai_precheck_skipped are computed by Apply from the rule (B9, B9b, B10, B11) and passed through otherwise.
UPDATE bounties
SET status = @to_status, hold_state = @hold_state, taker_id = @taker_id,
    due_at = sqlc.narg(due_at)::timestamptz, reject_reason = sqlc.narg(reject_reason)::text,
    result_public_at = sqlc.narg(result_public_at)::timestamptz, ai_precheck_skipped = @ai_precheck_skipped,
    version = version + 1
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

-- name: InsertSubmission :one
-- B5 (FR-BT-4): one row per submission; seq = submission_count + 1 of the locked bounty (uq_bounty_submissions).
INSERT INTO bounty_submissions (id, bounty_id, taker_id, seq, evidence_refs, note, created_at, updated_at)
VALUES (@id, @bounty_id, @taker_id, @seq, @evidence_refs, @note, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: SetSubmissionCount :execrows
-- B5: the bounty row is locked and was just moved by TransitionBounty in the same transaction.
UPDATE bounties SET submission_count = @submission_count WHERE id = @id AND status = 'ai_precheck';

-- name: ListDeadlineDue :many
-- Candidates of the B3 and B6 scan (FR-BT-4): open or in_progress with deadline <= now (idx_bounties_scan_deadline).
-- Read without a lock; each candidate is then locked in its own transaction with LockDeadlineDue. Keyset paging on
-- (deadline, id) after the last candidate of the previous pass, so rows that were skipped or failed in this run are
-- not read again and cannot hide the due bounties behind them.
SELECT id, deadline FROM bounties
WHERE status IN ('open', 'in_progress') AND deadline <= @now::timestamptz
  AND (deadline, id) > (@after_deadline::timestamptz, @after_id::bpchar)
ORDER BY deadline, id
LIMIT @lim;

-- name: LockDeadlineDue :many
-- Locks one scan candidate if it is still due and nobody else holds it (a request or another worker): SKIP LOCKED
-- leaves a busy row to the next tick, and the re-checked condition makes a second run a no-op.
SELECT * FROM bounties
WHERE id = @id AND status IN ('open', 'in_progress') AND deadline <= @now::timestamptz
FOR UPDATE SKIP LOCKED;

-- name: ListAcceptanceDue :many
-- Candidates of the B10 auto-accept scan (FR-BT-6, E55): pending_acceptance with due_at <= now (idx_bounties_scan_due).
-- Read without a lock; each candidate is then locked in its own transaction with LockAcceptanceDue. Keyset paging on
-- (due_at, id), as ListDeadlineDue.
SELECT id, due_at::timestamptz AS due_at FROM bounties
WHERE status = 'pending_acceptance' AND due_at <= @now::timestamptz
  AND (due_at, id) > (@after_due::timestamptz, @after_id::bpchar)
ORDER BY due_at, id
LIMIT @lim;

-- name: LockAcceptanceDue :many
-- Locks one auto-accept candidate if it is still pending and due and nobody else holds it: a poster's accept or
-- reject in flight keeps the row, SKIP LOCKED leaves it to the next tick, and the re-checked condition then no longer
-- matches (E55: the first one wins, the other writes nothing).
SELECT * FROM bounties
WHERE id = @id AND status = 'pending_acceptance' AND due_at <= @now::timestamptz
FOR UPDATE SKIP LOCKED;

-- name: ListResponseDue :many
-- Candidates of the B12 no-reply scan (FR-BT-7): rejected with due_at <= now (idx_bounties_scan_due). Read without a
-- lock; each candidate is then locked in its own transaction with LockResponseDue. Keyset paging on (due_at, id), as
-- ListAcceptanceDue.
SELECT id, due_at::timestamptz AS due_at FROM bounties
WHERE status = 'rejected' AND due_at <= @now::timestamptz
  AND (due_at, id) > (@after_due::timestamptz, @after_id::bpchar)
ORDER BY due_at, id
LIMIT @lim;

-- name: LockResponseDue :many
-- Locks one no-reply candidate if it is still rejected and due and nobody else holds it: a taker's accept-result in
-- flight keeps the row, SKIP LOCKED leaves it to the next tick, and the re-checked condition then no longer matches
-- (the first one wins, the other writes nothing).
SELECT * FROM bounties
WHERE id = @id AND status = 'rejected' AND due_at <= @now::timestamptz
FOR UPDATE SKIP LOCKED;

-- name: ListClaimBountyIDs :many
-- A claim's bounties that have not ended (any non-terminal status), plus those that ended at or after ended_since
-- (CI-B-004 (2), CI-A-006): newest first, at most max_ids. The end time is the created_at of the bounty_events row
-- that moved the bounty into its terminal status (written with the domain clock), not updated_at (set by a trigger
-- from the database clock). Uses idx_bounties_domain_list and idx_bounty_events_bounty.
SELECT b.id FROM bounties b
WHERE b.claim_id = @claim_id
  AND (b.status NOT IN ('completed', 'refunded', 'cancelled')
       OR EXISTS (
            SELECT 1 FROM bounty_events e
            WHERE e.bounty_id = b.id AND e.to_status = b.status AND e.created_at >= @ended_since::timestamptz))
ORDER BY b.created_at DESC, b.id DESC
LIMIT @max_ids::int;

-- The bounty hall (listBounties). Every filter is optional (NULL = no filter): status; mode (CI-C-011 (1));
-- poster_id or taker_id (mine=posted, mine=taken, CI-O-004); by_claim with claim_ids (the domain filter: the claim ids
-- come from the Directory, this module never reads the claims table). One query per sort order (CI-C-011 (2)), so
-- that each order can walk an index instead of sorting the filtered set; the three share the WHERE clause, and
-- CountBounties counts the same filters. Ids are compared as bpchar, the column type, so the poster and taker indexes
-- stay usable.

-- name: ListBountiesNewest :many
-- sort=newest (the default, CI-C-004 (2)): created_at descending, then id descending, so that two bounties created in
-- the same instant keep their order across pages.
SELECT id, claim_id, poster_id, mode, reward, status, deadline, min_reputation, created_at FROM bounties
WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(mode)::text IS NULL OR mode = sqlc.narg(mode)::text)
  AND (sqlc.narg(poster_id)::bpchar IS NULL OR poster_id = sqlc.narg(poster_id)::bpchar)
  AND (sqlc.narg(taker_id)::bpchar IS NULL OR taker_id = sqlc.narg(taker_id)::bpchar)
  AND (NOT @by_claim::bool OR claim_id = ANY(@claim_ids::bpchar[]))
ORDER BY created_at DESC, id DESC
LIMIT @lim::int OFFSET @off::int;

-- name: ListBountiesRewardDesc :many
-- sort=reward_desc: reward descending, then newest (created_at, id descending).
SELECT id, claim_id, poster_id, mode, reward, status, deadline, min_reputation, created_at FROM bounties
WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(mode)::text IS NULL OR mode = sqlc.narg(mode)::text)
  AND (sqlc.narg(poster_id)::bpchar IS NULL OR poster_id = sqlc.narg(poster_id)::bpchar)
  AND (sqlc.narg(taker_id)::bpchar IS NULL OR taker_id = sqlc.narg(taker_id)::bpchar)
  AND (NOT @by_claim::bool OR claim_id = ANY(@claim_ids::bpchar[]))
ORDER BY reward DESC, created_at DESC, id DESC
LIMIT @lim::int OFFSET @off::int;

-- name: ListBountiesDeadlineAsc :many
-- sort=deadline_asc: deadline ascending (the nearest first), then id ascending.
SELECT id, claim_id, poster_id, mode, reward, status, deadline, min_reputation, created_at FROM bounties
WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(mode)::text IS NULL OR mode = sqlc.narg(mode)::text)
  AND (sqlc.narg(poster_id)::bpchar IS NULL OR poster_id = sqlc.narg(poster_id)::bpchar)
  AND (sqlc.narg(taker_id)::bpchar IS NULL OR taker_id = sqlc.narg(taker_id)::bpchar)
  AND (NOT @by_claim::bool OR claim_id = ANY(@claim_ids::bpchar[]))
ORDER BY deadline ASC, id ASC
LIMIT @lim::int OFFSET @off::int;

-- name: CountBounties :one
-- Same filters as the ListBounties* queries (BountyPage.total).
SELECT count(*) FROM bounties
WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(mode)::text IS NULL OR mode = sqlc.narg(mode)::text)
  AND (sqlc.narg(poster_id)::bpchar IS NULL OR poster_id = sqlc.narg(poster_id)::bpchar)
  AND (sqlc.narg(taker_id)::bpchar IS NULL OR taker_id = sqlc.narg(taker_id)::bpchar)
  AND (NOT @by_claim::bool OR claim_id = ANY(@claim_ids::bpchar[]));

-- name: GetBountyTaker :one
-- TakerOf (bounty/api.go, CI-B-016 (2) option (a)): the taker and the claim of one bounty, without a lock.
SELECT taker_id, claim_id FROM bounties WHERE id = @id;

-- name: GetBounty :one
-- getBounty: the bounty row without a lock (a read-only transaction).
SELECT * FROM bounties WHERE id = @id;

-- name: ListBountyEvents :many
-- getBounty timeline: every transition of one bounty, oldest first (idx_bounty_events_bounty); id breaks ties of
-- events written in the same instant.
SELECT * FROM bounty_events WHERE bounty_id = @bounty_id ORDER BY created_at, id;

-- name: ListBountySubmissions :many
-- getBounty submissions, oldest first. seq counts per taker since migration 0007 (CI-A-013 (2)), so it no longer orders
-- the submissions of several takers; created_at does (id breaks a tie). The caller decides who may see which.
SELECT * FROM bounty_submissions WHERE bounty_id = @bounty_id ORDER BY created_at, id;

-- name: GetPrecheckInput :one
-- getPrecheckInput (api/internal.openapi.yaml, CI-D-001 (1)): one submission and its bounty's acceptance criteria.
-- Served for a submission in any state; read-only, no lock.
SELECT s.id, s.bounty_id, s.seq, s.evidence_refs, s.note, b.acceptance_criteria
FROM bounty_submissions s JOIN bounties b ON b.id = s.bounty_id
WHERE s.id = @id;

-- name: RecordPrecheckTask :execrows
-- Remembers which ai.precheck_requested task checks this submission, so that ai.task_failed (which carries only the
-- task_id) can be mapped back to it (CI-A-013 (1), migration 0007). Only while the result is still open and no task is
-- recorded: a redelivered dispatch writes nothing. A task id already recorded on another submission violates
-- uq_bounty_submissions_precheck_task.
UPDATE bounty_submissions
SET precheck_task_id = @task_id::bpchar, updated_at = @now::timestamptz
WHERE id = @id AND precheck_status = 'pending' AND precheck_task_id IS NULL;

-- name: FindSubmissionByPrecheckTask :many
-- The submission a pre-check task was recorded for (RecordPrecheckTask; uq_bounty_submissions_precheck_task).
SELECT id, bounty_id FROM bounty_submissions WHERE precheck_task_id = @task_id::bpchar;

-- name: LockSubmission :one
-- Taken after the bounty row lock (the order Submit uses), never before.
SELECT * FROM bounty_submissions WHERE id = @id FOR UPDATE;

-- name: SetPrecheckOutcome :execrows
-- Stores the pre-check outcome (pass, fail or skipped) once: a submission whose outcome is already stored is left
-- alone.
UPDATE bounty_submissions
SET precheck_status = @precheck_status, updated_at = @now::timestamptz, ai_precheck_result = @result::jsonb
WHERE id = @id AND precheck_status = 'pending';

-- name: RecordPrecheckFailure :execrows
-- B7 and B8 (docs/state-machines.md §1): B7 counts the failure (pre_check_count + 1). B8 appends the old taker to
-- excluded_taker_ids (E61) and resets submission_count and pre_check_count to 0, so the next taker has its own three
-- submissions (CI-A-013 (2)). Runs right after TransitionBounty on the same locked row.
UPDATE bounties
SET pre_check_count = CASE WHEN @reopen::bool THEN 0 ELSE pre_check_count + 1 END,
    submission_count = CASE WHEN @reopen::bool THEN 0 ELSE submission_count END,
    excluded_taker_ids = CASE WHEN @reopen::bool THEN array_append(excluded_taker_ids, @old_taker::bpchar)
                              ELSE excluded_taker_ids END
WHERE id = @id;

-- name: ListPrecheckDue :many
-- Candidates of the pre-check timeout scan (B9b, CI-A-013 (3)): ai_precheck bounties whose current submission (this
-- taker's, seq = submission_count; B5 writes it in the transaction that enters ai_precheck) is older than the cutoff
-- and still pending. Read without a lock (idx_bounties_list, then uq_bounty_submissions); each candidate is then locked
-- in its own transaction with LockPrecheckDue. Keyset paging on (entered_at, id), as ListDeadlineDue.
SELECT b.id, s.created_at AS entered_at FROM bounties b
JOIN bounty_submissions s ON s.bounty_id = b.id AND s.taker_id = b.taker_id AND s.seq = b.submission_count
WHERE b.status = 'ai_precheck' AND s.precheck_status = 'pending' AND s.created_at <= @cutoff::timestamptz
  AND (s.created_at, b.id) > (@after_entered::timestamptz, @after_id::bpchar)
ORDER BY s.created_at, b.id
LIMIT @lim;

-- name: LockPrecheckDue :many
-- Locks one pre-check timeout candidate if it is still in ai_precheck and nobody else holds it: a result handler in
-- flight keeps the row, SKIP LOCKED leaves it to the next tick, and the re-check then no longer matches (the first one
-- wins, the other writes nothing). The current submission is locked next with LockSubmission and checked again.
SELECT * FROM bounties WHERE id = @id AND status = 'ai_precheck' FOR UPDATE SKIP LOCKED;

-- name: RecordVerifyTask :execrows
-- FR-BT-11, CI-A-028 (1): the verify task the dispatcher sends now for an AI bounty that still waits for the
-- verifier. Each attempt overwrites the previous task; a bounty in any other state or mode is left as it is.
UPDATE bounties SET ai_verify_task_id = @task_id
WHERE id = @id AND mode = 'ai' AND status IN ('open', 'in_progress');

-- name: LockBountyByVerifyTask :one
-- FR-BT-11, CI-A-028 (1): the bounty whose current verify task is task_id (uq_bounties_ai_verify_task), locked.
SELECT * FROM bounties WHERE ai_verify_task_id = @task_id FOR UPDATE;

-- name: ClearVerifyTask :execrows
-- FR-BT-11: the result or the failure of the current verify task has been applied; a redelivery of it (another
-- event_id) then finds no bounty, also after B7 has put the bounty back in in_progress for the next attempt.
UPDATE bounties SET ai_verify_task_id = NULL WHERE id = @id AND ai_verify_task_id = @task_id;

-- name: LastReturnedSubmissionItems :one
-- getVerifyInput (CI-D-015 (1)): the evidence of the submission the pre-check returned last (B7). Ordered by seq, not
-- by created_at (the writer's clock): seq increases per taker, so the current taker's submissions come first (a
-- reopen, B8, gives a human bounty a new taker who starts again at 1; an AI bounty keeps one taker).
SELECT s.evidence_refs FROM bounty_submissions s JOIN bounties b ON b.id = s.bounty_id
WHERE s.bounty_id = @bounty_id AND s.precheck_status = 'fail'
ORDER BY (s.taker_id = b.taker_id) DESC NULLS LAST, s.seq DESC, s.created_at DESC, s.id DESC LIMIT 1;

-- name: GetVerifyInputBounty :one
-- getVerifyInput: the bounty's claim and acceptance criteria, in any state.
SELECT id, claim_id, acceptance_criteria FROM bounties WHERE id = @id;

-- name: SetSubmissionAIProcess :execrows
-- FR-BT-11: what the AI verifier did for this submission (ai.verify_completed.payload.process, migration 0015).
-- Written once, in the transaction that inserts the submission.
UPDATE bounty_submissions SET ai_process = @ai_process::jsonb WHERE id = @id AND ai_process IS NULL;

-- name: GetCurrentSubmission :one
-- The submission the bounty waits on in ai_precheck: the current taker's latest (seq = submission_count).
SELECT id FROM bounty_submissions WHERE bounty_id = @bounty_id AND taker_id = @taker_id::bpchar AND seq = @seq;

-- name: ReconcileUserSums :many
-- Per user, what the bounties say the ledger must hold (docs/state-machines.md §7, CI-A-008 (2)): as poster, Σ fee
-- (consumption), Σ reward + hold of bounties that have not ended (frozen), Σ reward of completed bounties (paid to
-- the taker); as taker, Σ reward of completed bounties (earned). A bounty completed by mediation (B16) paid only part
-- of its reward to the taker: it counts 0 here and ReconcileMediatedBounties gives it to the caller, who adds the
-- taker's part from the case's ratio. user_ids NULL = every user.
WITH b AS (
  SELECT poster_id, taker_id, status, fee, compensation_hold,
         CASE WHEN status = 'completed' AND EXISTS (SELECT 1 FROM bounty_events e
                WHERE e.bounty_id = bounties.id AND e.to_status = 'completed' AND e.reason = 'mediated')
              THEN 0 ELSE reward END AS settled,
         reward
  FROM bounties
  WHERE sqlc.narg('user_ids')::bpchar[] IS NULL
     OR poster_id = ANY(sqlc.narg('user_ids')::bpchar[]) OR taker_id = ANY(sqlc.narg('user_ids')::bpchar[])),
roles AS (
  SELECT poster_id AS user_id, fee,
         CASE WHEN status NOT IN ('completed', 'refunded', 'cancelled') THEN reward + compensation_hold ELSE 0 END AS frozen,
         CASE WHEN status = 'completed' THEN settled ELSE 0 END AS paid,
         0::bigint AS earned
  FROM b
  UNION ALL
  SELECT taker_id, 0, 0, 0, settled FROM b WHERE status = 'completed' AND taker_id IS NOT NULL)
SELECT user_id::text AS user_id, SUM(fee)::bigint AS fees, SUM(frozen)::bigint AS frozen,
       SUM(paid)::bigint AS rewards_paid, SUM(earned)::bigint AS rewards_earned
FROM roles
WHERE sqlc.narg('user_ids')::bpchar[] IS NULL OR user_id = ANY(sqlc.narg('user_ids')::bpchar[])
GROUP BY user_id
ORDER BY user_id;

-- name: ReconcileCompensatedBounties :many
-- Completed bounties of a user (poster or taker) that went through arbitration, or consumed their hold, and were not
-- mediated (B14): their money also moved by P-COMPENSATE, whose split module arbitration records (arbitrations
-- compensation and compensation_taker, arbitration_members.compensation; CI-A-024, migration 0013); the caller joins it
-- (cmd/worker/reconcile). B15 (refund + release), B16 (ReconcileMediatedBounties) and live arbitrating bounties are
-- modelled elsewhere.
SELECT b.id, b.poster_id::text AS poster_id, COALESCE(b.taker_id, '')::text AS taker_id, b.hold_state,
       b.compensation_hold FROM bounties b
WHERE (sqlc.narg('user_ids')::bpchar[] IS NULL
       OR b.poster_id = ANY(sqlc.narg('user_ids')::bpchar[]) OR b.taker_id = ANY(sqlc.narg('user_ids')::bpchar[]))
  AND b.status = 'completed'
  AND (b.hold_state = 'consumed'
       OR EXISTS (SELECT 1 FROM bounty_events e WHERE e.bounty_id = b.id AND e.to_status = 'arbitrating'))
  AND NOT EXISTS (SELECT 1 FROM bounty_events e
                  WHERE e.bounty_id = b.id AND e.to_status = 'completed' AND e.reason = 'mediated')
ORDER BY b.id;

-- name: ReconcileMediatedBounties :many
-- Bounties of a user (poster or taker) completed by mediation (B16): P-MEDIATE paid the taker floor(reward × ratio /
-- 100) and returned the rest to the poster (conventions §3). The ratio is module arbitration's (arbitration_rounds);
-- the caller joins it (cmd/worker/reconcile).
SELECT b.id, b.poster_id::text AS poster_id, COALESCE(b.taker_id, '')::text AS taker_id, b.reward FROM bounties b
WHERE (sqlc.narg('user_ids')::bpchar[] IS NULL
       OR b.poster_id = ANY(sqlc.narg('user_ids')::bpchar[]) OR b.taker_id = ANY(sqlc.narg('user_ids')::bpchar[]))
  AND b.status = 'completed'
  AND EXISTS (SELECT 1 FROM bounty_events e WHERE e.bounty_id = b.id AND e.to_status = 'completed' AND e.reason = 'mediated')
ORDER BY b.id;

-- name: ArbitratedPostedBy :many
-- The bounties poster_id published that went to arbitration (B13 wrote a bounty_events row to arbitrating), for module
-- arbitration (listMyArbitrations role=party, UserMe.pending_arbitrations). idx_bounties_poster, then
-- idx_bounty_events_bounty per bounty.
SELECT b.id FROM bounties b
WHERE b.poster_id = @poster_id::char(26)
  AND EXISTS (SELECT 1 FROM bounty_events e WHERE e.bounty_id = b.id AND e.to_status = 'arbitrating')
ORDER BY b.id;

-- name: BountyClaimIDs :many
-- The claim of each bounty among ids (module arbitration: the title of a kind=bounty case). Primary key.
SELECT id, claim_id FROM bounties WHERE id = ANY(@ids::bpchar[]) ORDER BY id;

-- name: ReferencedMaterialKeys :many
-- Which of keys a bounty submission refers to (evidence_refs[*].material_keys), for the clean-up job of unused uploads
-- (CI-O-012 (3), module claim's worker job). One statement for the whole list: one sequential scan of
-- bounty_submissions that expands the stored keys and matches them against the list; there is no index on the JSON.
-- An item whose material_keys is absent or not an array refers to nothing.
SELECT DISTINCT mk.key::text AS object_key
FROM bounty_submissions s
CROSS JOIN LATERAL jsonb_array_elements(s.evidence_refs) AS e(item)
CROSS JOIN LATERAL jsonb_array_elements_text(
  CASE WHEN jsonb_typeof(e.item -> 'material_keys') = 'array' THEN e.item -> 'material_keys' ELSE '[]'::jsonb END
) AS mk(key)
WHERE mk.key = ANY(@keys::text[]);

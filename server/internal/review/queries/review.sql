-- Queries of the review module (review_panels, review_votes; docs/state-machines.md §3, FR-RV-1, FR-RV-2).
-- Generated into internal/review/reviewdb by `make gen`.

-- name: LastPanel :one
-- The claim's newest panel round and the time its newest panel opened (epoch when none): the entry scan opens a new
-- panel only for evidence created after that, so a panel that closed without a verdict (C3) is not reopened on the
-- evidence it was given. created_at, not updated_at: the touch trigger sets updated_at from the database clock, while
-- evidences.created_at and review_panels.created_at both come from the application clock.
SELECT COALESCE(max(round), 0)::integer AS round,
       COALESCE(max(created_at), 'epoch'::timestamptz)::timestamptz AS opened_at
FROM review_panels WHERE claim_id = @claim_id;

-- name: RecusedOnClaim :many
-- Reviewers who recused on any panel of the claim: never assigned to it again (PRD FR-RV-1 已回避者).
SELECT DISTINCT v.reviewer_id
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE p.claim_id = @claim_id AND v.status = 'recused'
ORDER BY v.reviewer_id;

-- name: PendingCounts :many
-- The open review tasks of each candidate (待办): fewer open tasks, more weight in the random draw.
SELECT v.reviewer_id, count(*)::bigint AS n
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = ANY(@reviewer_ids::bpchar[]) AND v.status = 'assigned' AND p.status = 'open'
GROUP BY v.reviewer_id;

-- name: InsertPanel :exec
-- C1, C5, C6: due_at = opened + review.vote_hours, the voting deadline of the panel (CI-B-017 (4)); verdict_seq = the
-- claim's verdict round the panel belongs to (C1 and C5: the claim's verdict_seq; C6: the new one; CI-B-021 (4)).
INSERT INTO review_panels (id, claim_id, status, round, verdict_seq, due_at, created_at, updated_at)
VALUES (@id, @claim_id, 'open', @round, @verdict_seq::integer, @due_at, @now, @now);

-- name: InsertAssignment :exec
INSERT INTO review_votes (id, panel_id, reviewer_id, status, created_at, updated_at)
VALUES (@id, @panel_id, @reviewer_id, 'assigned', @now, @now);

-- name: LockVotePanel :one
-- voteReview: the task and its panel, the panel row locked FOR UPDATE, so the votes of one panel are serialised and
-- the panel closes exactly once. The task columns may be older than the lock; CastVote's state condition decides.
SELECT v.id, v.panel_id, v.reviewer_id, v.status, p.claim_id, p.status AS panel_status, p.version AS panel_version
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.id = @id
FOR UPDATE OF p;

-- name: CastVote :execrows
-- One vote per task, never edited: 0 rows = the task is not open any more (409).
UPDATE review_votes
SET status = 'voted', decision = @decision::text, reason = @reason::text, voted_at = @now::timestamptz,
    updated_at = @now::timestamptz
WHERE id = @id AND status = 'assigned';

-- name: PanelVotes :many
SELECT id, reviewer_id, status, decision FROM review_votes WHERE panel_id = @panel_id ORDER BY reviewer_id;

-- name: ClosePanel :execrows
-- C2 or C3 with R1: state and version in WHERE (docs/state-machines.md §0 rule 2); closed_at is the cut-off of the
-- verdict the panel made (CI-B-021 (4)).
UPDATE review_panels
SET status = 'closed', closed_at = @now::timestamptz, dissent_reviewer_id = sqlc.narg('dissent_reviewer_id'),
    dissent_decision = sqlc.narg('dissent_decision'), dissent_until = sqlc.narg('dissent_until'),
    version = version + 1, updated_at = @now
WHERE id = @id AND status = 'open' AND version = @version;

-- name: ListOpenTasks :many
-- listAssignedReviews status=open: the panels waiting for my vote, oldest first.
SELECT v.id, v.panel_id, p.claim_id, p.status AS panel_status, p.due_at, v.decision,
       p.dissent_reviewer_id, p.dissent_until
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = @reviewer_id AND v.status = 'assigned' AND p.status = 'open'
ORDER BY v.created_at, v.id
LIMIT @lim OFFSET @off;

-- name: CountOpenTasks :one
SELECT count(*)::bigint
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = @reviewer_id AND v.status = 'assigned' AND p.status = 'open';

-- name: ListClosedTasks :many
-- listAssignedReviews status=closed: the panels I voted on that closed at or after @since (now − 7 days), newest first.
SELECT v.id, v.panel_id, p.claim_id, p.status AS panel_status, p.due_at, v.decision,
       p.dissent_reviewer_id, p.dissent_until
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = @reviewer_id AND v.status = 'voted' AND p.status = 'closed' AND p.updated_at >= @since
ORDER BY p.updated_at DESC, v.id DESC
LIMIT @lim OFFSET @off;

-- name: CountClosedTasks :one
SELECT count(*)::bigint
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = @reviewer_id AND v.status = 'voted' AND p.status = 'closed' AND p.updated_at >= @since;

-- name: ClosedPanelVotes :many
-- listClaimReviews (FR-RV-2): the cast votes of the claim's closed panels, newest round first. An open panel is never
-- read here, so no vote is public before its panel closes; a recused task (replaced without voting) has no decision
-- and is left out by status = 'voted'.
SELECT p.id AS panel_id, p.round, v.reviewer_id, v.decision::text AS decision, v.reason::text AS reason,
       v.voted_at::timestamptz AS voted_at
FROM review_panels p JOIN review_votes v ON v.panel_id = p.id
WHERE p.claim_id = @claim_id AND p.status = 'closed' AND v.status = 'voted'
ORDER BY p.round DESC, p.id, v.voted_at, v.id;

-- name: DuePanels :many
-- The voting-deadline scan (CI-B-017 (4)): open panels whose deadline has passed at @now, in (due, id) order after the
-- keyset cursor (@after_due, @after_id), so panels that wait for a replacement every run cannot starve the others. A
-- panel opened before migration 0011 has due_at NULL; its deadline is created_at + @vote_hours.
SELECT id, due::timestamptz AS due
FROM (SELECT id, COALESCE(due_at, created_at + make_interval(hours => @vote_hours::integer)) AS due
      FROM review_panels WHERE status = 'open') d
WHERE due <= @now::timestamptz AND (due, id) > (@after_due::timestamptz, @after_id::bpchar)
ORDER BY due, id
LIMIT @lim;

-- name: LockOpenPanel :one
-- ReplaceLate: the panel row locked FOR UPDATE (the lock voteReview takes first, so a vote and the scan are
-- serialised); no row = closed or unknown.
SELECT id, claim_id, due_at, created_at, version
FROM review_panels
WHERE id = @id AND status = 'open'
FOR UPDATE;

-- name: RecuseTask :execrows
-- A reviewer who has not voted by the deadline is recused (permanent for the claim, RecusedOnClaim). 0 rows = the task
-- was voted on meanwhile (cannot happen while the panel lock is held).
UPDATE review_votes SET status = 'recused', updated_at = @now
WHERE id = @id AND status = 'assigned';

-- name: ExtendPanel :execrows
-- After a replacement: a new deadline of review.vote_hours for the panel; state and version in WHERE.
UPDATE review_panels SET due_at = @due_at, version = version + 1, updated_at = @now
WHERE id = @id AND status = 'open' AND version = @version;

-- name: LatestClosedPanel :many
-- The claim's newest closed panel (highest round): while a claim is provisional or final it is the panel whose C2
-- made the verdict (C8 and C9 open no panel). Empty when the claim has none.
SELECT id FROM review_panels WHERE claim_id = @claim_id AND status = 'closed' ORDER BY round DESC LIMIT 1;

-- name: MarkSettlementProcessed :execrows
-- The reputation-settler's processed_events row, on the transaction of the settlement; 0 rows = handled before.
INSERT INTO processed_events (consumer_group, event_id, processed_at) VALUES (@consumer_group, @event_id, @now)
ON CONFLICT DO NOTHING;

-- name: LockPanelForArbitration :one
-- The facts R2 checks (FR-RV-8, a1's arbitration.Reviews): the panel row FOR UPDATE first, then the claim, the lock
-- order of voteReview and the deadline scan (CI-A-022 (2)).
SELECT id, claim_id, status, dissent_reviewer_id, dissent_decision, dissent_until
FROM review_panels WHERE id = @id FOR UPDATE;

-- name: PanelForArbitration :one
-- review.Panel (CI-A-027 (1)): the same facts without a lock, for getArbitration's read-only transaction and the A2
-- draw's exclusions.
SELECT claim_id, status, dissent_decision FROM review_panels WHERE id = @id;

-- name: LatestClosedPanelClosedAt :many
-- C8 and C9 with the acceptance time (CI-B-020 (6)): the claim's newest closed panel (the one whose verdict the
-- arbitration judged) and when it closed. closed_at is NULL only for a panel closed before migration 0014 that the
-- back-fill missed.
SELECT id, closed_at FROM review_panels WHERE claim_id = @claim_id AND status = 'closed' ORDER BY round DESC LIMIT 1;

-- name: MarkDissentUpheld :execrows
-- C9 (CI-B-026 (1)): the dissent of the closed panel @id was upheld at @upheld_at, on FlipVerdict's transaction (the
-- panel row is already locked FOR UPDATE). Only once: a panel flipped before keeps its first time (0 rows).
UPDATE review_panels SET dissent_upheld_at = @upheld_at
WHERE id = @id AND status = 'closed' AND dissent_decision IS NOT NULL AND dissent_upheld_at IS NULL;

-- name: ClaimCastVotes :many
-- Every cast vote of the claim's closed panels (FR-RV-5): the overturn recompute finds round n's deciding panel among
-- them through the review_agreed rows its settlement wrote.
SELECT v.id, v.panel_id, v.reviewer_id, v.decision::text AS decision, v.voted_at::timestamptz AS voted_at
FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE p.claim_id = @claim_id AND p.status = 'closed' AND v.status = 'voted'
ORDER BY v.id;

-- name: SettlementProcessed :one
-- Whether the reputation-settler handled this event before (the batched recompute checks first, FR-RV-5).
SELECT EXISTS (SELECT 1 FROM processed_events WHERE consumer_group = @consumer_group AND event_id = @event_id);

-- name: CompletedReviews :one
-- A user's completed reviews (FR-AC-6, the arbitrator switch; the same count as A2's eligibility, CI-A-023 (6)): votes
-- cast on review panels that have closed. A vote on an open panel is not a completed review yet.
SELECT count(*) FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
WHERE v.reviewer_id = @reviewer_id AND v.status = 'voted' AND p.status = 'closed';

-- name: RoundDecidingPanel :many
-- The deciding panel of verdict round @verdict_seq (CI-B-021 (4)): the newest closed panel of that round. A round that
-- ended final ended with a C2 (final needs provisional, and only C2 makes a claim provisional), and any panel opened
-- later in the same round (C5) would have to close again before the claim could be final, so the newest one decided.
-- Empty when the round has no panel with verdict_seq set (panels opened before migration 0014: the caller falls back).
-- dissent_upheld_at set: C9 made dissent_decision the verdict (CI-B-026 (1)).
SELECT id, closed_at, dissent_decision, dissent_upheld_at
FROM review_panels
WHERE claim_id = @claim_id AND status = 'closed' AND verdict_seq = @verdict_seq::integer
ORDER BY round DESC
LIMIT 1;

-- name: ClaimDissentPanels :many
-- review.Dissenters (FR-AC-5, CI-B-028 (2)): the claim's closed panels with a dissenter and who it is, for the
-- notifier of review.arbitration_status_changed (the dissenter is the party asked for a statement). Read-only, no
-- lock. Like LatestClosedPanel it has no index of its own (review_panels has only the partial one on open panels); it
-- runs once per arbitration that reaches awaiting_statements, never on a request path.
SELECT id, dissent_reviewer_id::text AS dissent_reviewer_id
FROM review_panels
WHERE claim_id = @claim_id AND status = 'closed' AND dissent_reviewer_id IS NOT NULL
ORDER BY round DESC;

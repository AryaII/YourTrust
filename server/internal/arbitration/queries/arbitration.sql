-- Queries of module arbitration (agent A). Tables: arbitrations, arbitration_members, arbitration_rounds,
-- arbitration_statements (db/schema-overview.md). Every write runs on the caller's transaction.

-- name: InsertBountyArbitration :one
-- A1 for kind=bounty, created by B13 in the same transaction (docs/state-machines.md §1, §2). The unique key on
-- bounty_id is the last guard of "once per bounty" (E6).
INSERT INTO arbitrations (id, kind, bounty_id, requested_by, status, compensation_hold, created_at, updated_at)
VALUES (@id, 'bounty', @bounty_id::char(26), @requested_by::char(26),'accepted', @compensation_hold, @now, @now)
RETURNING *;

-- name: ArbitrationIDForBounty :one
SELECT id FROM arbitrations WHERE bounty_id = @bounty_id::char(26);

-- name: GetArbitration :one
SELECT * FROM arbitrations WHERE id = @id;

-- name: ListArbitrationMembers :many
SELECT * FROM arbitration_members WHERE arbitration_id = @arbitration_id ORDER BY created_at, id;

-- name: ListArbitrationRounds :many
SELECT * FROM arbitration_rounds WHERE arbitration_id = @arbitration_id ORDER BY n;

-- name: ListArbitrationStatements :many
SELECT * FROM arbitration_statements WHERE arbitration_id = @arbitration_id ORDER BY created_at, id;

-- name: ListAssignable :many
-- A2 scan (R3 for kind=review): cases of both kinds still waiting for their arbitrators, oldest first, after the cursor (created_at, id). A
-- case without enough eligible arbitrators stays accepted (docs/state-machines.md §2 A2), so the scan pages on through
-- the whole set instead of retrying the first page. due_at IS NULL holds for every accepted case (A1 leaves it unset,
-- A2 sets it) and lets the planner use idx_arbitrations_scan_due.
SELECT id, created_at FROM arbitrations
WHERE status = 'accepted' AND due_at IS NULL
  AND (created_at, id) > (@after_created::timestamptz, @after_id::text)
ORDER BY created_at, id
LIMIT @lim;

-- name: LockAssignable :many
-- A2: the case row locked, only while it is still accepted. SKIP LOCKED: a case another scanner holds is skipped
-- (docs/state-machines.md §0 rule 3), so two scanners never draw for one case.
SELECT * FROM arbitrations WHERE id = @id AND status = 'accepted' FOR UPDATE SKIP LOCKED;

-- name: LockArbitration :one
-- voteArbitration: the case row locked FOR UPDATE, so the votes of one case are serialised and it closes once.
SELECT * FROM arbitrations WHERE id = @id FOR UPDATE;

-- name: OpenWorkload :many
-- The open arbitration work of each candidate (待办): active seats without a vote in cases that are not closed. Fewer
-- open seats, more weight in the A2 draw.
SELECT m.arbitrator_id, count(*)::bigint AS n
FROM arbitration_members m JOIN arbitrations a ON a.id = m.arbitration_id
WHERE m.arbitrator_id = ANY(@arbitrator_ids::bpchar[]) AND m.status = 'active' AND m.vote IS NULL
  AND a.status <> 'closed'
GROUP BY m.arbitrator_id;

-- name: InsertMember :exec
INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, status, created_at, updated_at)
VALUES (@id, @arbitration_id, @arbitrator_id, 'active', @now, @now);

-- name: AssignArbitration :one
-- A2: accepted → awaiting_statements, due_at = now + arbitration.statement_hours. State and version in WHERE
-- (docs/state-machines.md §0 rule 2).
UPDATE arbitrations
SET status = 'awaiting_statements', due_at = @due_at::timestamptz, version = version + 1, updated_at = @now
WHERE id = @id AND status = 'accepted' AND version = @version
RETURNING *;

-- name: CastArbitrationVote :execrows
-- A7: one vote per seat, never edited; 0 rows = the seat is recused or has voted already.
UPDATE arbitration_members
SET vote = @vote::text, reason = @reason::text, voted_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status = 'active' AND vote IS NULL;

-- name: MoveArbitration :one
-- A transition that neither opens nor closes the case (A3 awaiting_statements → mediating round 1; A5 a new mediation
-- round; A6 mediating → deciding): status, round and due_at as given. State and version in WHERE
-- (docs/state-machines.md §0 rule 2).
UPDATE arbitrations
SET status = @to_status::text, round = @round::smallint, due_at = @due_at::timestamptz, version = version + 1,
    updated_at = @now
WHERE id = @id AND status = @from_status::text AND version = @version
RETURNING *;

-- name: InsertRound :one
-- A3 (round 1) and A5 (rounds 2 and 3): the ratio proposed to the parties and their deadline.
INSERT INTO arbitration_rounds (id, arbitration_id, n, ratio, deadline, created_at, updated_at)
VALUES (@id, @arbitration_id, @n::smallint, @ratio::smallint, @deadline::timestamptz, @now, @now)
RETURNING *;

-- name: GetRound :one
SELECT * FROM arbitration_rounds WHERE arbitration_id = @arbitration_id AND n = @n::smallint;

-- name: RespondRound :one
-- respondMediation: one answer per party and round, never edited; no row = that party has answered this round.
UPDATE arbitration_rounds
SET poster_resp = CASE WHEN @side::text = 'poster' THEN @response::text ELSE poster_resp END,
    taker_resp  = CASE WHEN @side::text = 'taker'  THEN @response::text ELSE taker_resp END,
    updated_at = @now
WHERE id = @id
  AND ((@side::text = 'poster' AND poster_resp IS NULL) OR (@side::text = 'taker' AND taker_resp IS NULL))
RETURNING *;

-- name: InsertStatement :one
-- submitStatement: one statement per party and case (uq_arbitration_statements is the last guard).
INSERT INTO arbitration_statements (id, arbitration_id, user_id, body, created_at, updated_at)
VALUES (@id, @arbitration_id, @user_id, @body, @now, @now)
RETURNING *;

-- name: ListDue :many
-- The 48 h scans (FR-AR-4; R3d and the deciding expiry of kind=review, FR-RV-8): cases of both kinds whose deadline has passed in a state with a deadline, oldest deadline
-- first, after the cursor (due_at, id), so a deciding case that waits for replacement arbitrators cannot starve the
-- others. idx_arbitrations_scan_due (due_at WHERE status <> 'closed').
SELECT id, due_at::timestamptz AS due_at FROM arbitrations
WHERE status IN ('awaiting_statements', 'mediating', 'deciding') AND due_at <= @now::timestamptz
  AND (due_at, id) > (@after_due::timestamptz, @after_id::text)
ORDER BY due_at, id
LIMIT @lim;

-- name: LockDue :many
-- The case row locked while its deadline has passed in a state with a deadline. SKIP LOCKED: a case another scanner or
-- a party's request holds is skipped (docs/state-machines.md §0 rule 3); the state and due_at condition drops a case
-- that a human action moved on.
SELECT * FROM arbitrations
WHERE id = @id AND status IN ('awaiting_statements', 'mediating', 'deciding') AND due_at <= @now::timestamptz
FOR UPDATE SKIP LOCKED;

-- name: MarkDefaulted :exec
-- A3d: which party did not submit a statement by the deadline. Runs right before the case closes, in its transaction.
UPDATE arbitrations SET applicant_defaulted = @applicant::boolean, respondent_defaulted = @respondent::boolean
WHERE id = @id AND status = 'awaiting_statements';

-- name: TouchArbitration :execrows
-- A8 (FR-AR-6): the panel changed without a state change; version + 1 so the change is visible to readers that
-- compare versions. State and version in WHERE.
UPDATE arbitrations SET version = version + 1, updated_at = @now
WHERE id = @id AND status = @status::text AND version = @version;

-- name: RetireSeat :execrows
-- The deciding expiry (A7, CI-007) and a recusal (A8, FR-AR-6): an active seat without a vote is retired (recused,
-- permanent for the case) so a replacement can be drawn; reason is the system's text or the arbitrator's own. 0 rows =
-- the seat voted or is already recused.
UPDATE arbitration_members SET status = 'recused', recuse_reason = @reason::text, updated_at = @now
WHERE id = @id AND status = 'active' AND vote IS NULL;

-- name: MediatedRatios :many
-- The ratio of the accepted round of each closed, mediated kind=bounty case among bounty_ids (the reconciliation,
-- B16).
SELECT a.bounty_id::text AS bounty_id, r.ratio
FROM arbitrations a JOIN arbitration_rounds r ON r.arbitration_id = a.id AND r.n = a.round
WHERE a.bounty_id = ANY(@bounty_ids::bpchar[]) AND a.kind = 'bounty' AND a.status = 'closed' AND a.outcome = 'mediated'
ORDER BY a.bounty_id;

-- name: CloseArbitration :one
-- A7 (closed_by vote), A3d and A4: the case closes with its outcome; due_at is cleared. compensation is what
-- P-COMPENSATE paid (the hold for outcome taker, else 0; ck_arbitrations_comp keeps it within the hold) and
-- compensation_taker the taker's part of it (CI-A-024, migration 0013; 0 for any other outcome). State and version in
-- WHERE.
UPDATE arbitrations
SET status = 'closed', outcome = @outcome::text, closed_by = @closed_by::text, compensation = @compensation::bigint,
    compensation_taker = @compensation_taker::bigint, due_at = NULL, version = version + 1, updated_at = @now
WHERE id = @id AND status = @from_status::text AND version = @version
RETURNING *;

-- name: PayActiveMembers :execrows
-- B14 (CI-A-024): each active arbitrator's part of P-COMPENSATE; a recused member keeps 0
-- (ck_arbitration_members_comp). The caller checks that exactly three rows changed.
UPDATE arbitration_members SET compensation = @each::bigint, updated_at = @now
WHERE arbitration_id = @arbitration_id AND status = 'active';

-- name: CompensationSplits :many
-- The recorded split of P-COMPENSATE of each kind=bounty case closed for the taker among bounty_ids (the
-- reconciliation, B14): the whole compensation, the taker's part and the arbitrators' parts summed; the platform's
-- part is the rest.
SELECT a.bounty_id::text AS bounty_id, a.compensation, a.compensation_taker,
       COALESCE((SELECT SUM(m.compensation) FROM arbitration_members m WHERE m.arbitration_id = a.id), 0)::bigint
         AS compensation_arbitrators
FROM arbitrations a
WHERE a.bounty_id = ANY(@bounty_ids::bpchar[]) AND a.kind = 'bounty' AND a.status = 'closed' AND a.outcome = 'taker'
ORDER BY a.bounty_id;

-- name: MemberCompensations :many
-- Σ of what each arbitrator was paid by P-COMPENSATE over the kind=bounty cases closed for the taker (the
-- reconciliation, B14), for the users in user_ids (NULL = every arbitrator). Members with 0 are left out.
SELECT m.arbitrator_id::text AS arbitrator_id, SUM(m.compensation)::bigint AS compensation
FROM arbitration_members m JOIN arbitrations a ON a.id = m.arbitration_id
WHERE a.kind = 'bounty' AND a.status = 'closed' AND a.outcome = 'taker' AND m.compensation > 0
  AND (sqlc.narg('user_ids')::bpchar[] IS NULL OR m.arbitrator_id = ANY(sqlc.narg('user_ids')::bpchar[]))
GROUP BY m.arbitrator_id
ORDER BY m.arbitrator_id;

-- name: InsertReviewArbitration :one
-- R2 (FR-RV-8): A1 for kind=review, in the transaction that checked R2's facts with the panel and the claim locked.
-- The unique key on panel_id is the last guard of "once per panel" (E63 "已申请").
INSERT INTO arbitrations (id, kind, claim_id, panel_id, requested_by, status, created_at, updated_at)
VALUES (@id, 'review', @claim_id::char(26), @panel_id::char(26), @requested_by::char(26), 'accepted', @now, @now)
RETURNING *;

-- name: ArbitrationIDForPanel :one
SELECT id FROM arbitrations WHERE panel_id = @panel_id::char(26);

-- name: PanelArbitrations :many
-- For module B (listAssignedReviews, R2's "no arbitration for this panel yet", CI-B-017 (5)): the arbitration of each
-- panel among panel_ids that has one. uq on arbitrations.panel_id.
SELECT panel_id::text AS panel_id, id FROM arbitrations
WHERE panel_id = ANY(@panel_ids::bpchar[])
ORDER BY panel_id;

-- listMyArbitrations and PendingCount. KEEP IN SYNC: the pending conditions are written three times, in
-- ListArbitratorCases, ListPartyCases and CountPendingCases, and must equal what allowed_actions offers (service.go
-- view, mediationActions, statementAction). TestFR_AC_7_ListMyArbitrations_* compare the count with the lists.

-- name: CountArbitratorCases :one
-- listMyArbitrations role=arbitrator: the cases user_id is or was a member of (recused included).
-- idx_arbitration_members_arbitrator.
SELECT count(*) FROM arbitration_members m WHERE m.arbitrator_id = @user_id::char(26);

-- name: ListArbitratorCases :many
-- listMyArbitrations role=arbitrator, one page: pending (an active member who has not voted while the case is
-- deciding: the vote allowed_action) first, then newest first.
SELECT a.id, a.kind, a.bounty_id, a.claim_id, a.status, a.due_at, a.created_at,
       (m.status = 'active' AND m.vote IS NULL AND a.status = 'deciding')::boolean AS pending
FROM arbitration_members m JOIN arbitrations a ON a.id = m.arbitration_id
WHERE m.arbitrator_id = @user_id::char(26)
ORDER BY pending DESC, a.created_at DESC, a.id DESC
LIMIT @lim OFFSET @off;

-- name: CountPartyCases :one
-- listMyArbitrations role=party: the cases user_id requested (the taker of kind bounty, the dissenter of kind
-- review) or answers as the poster (posted: module bounty's ArbitratedPostedBy).
SELECT count(*) FROM arbitrations a
WHERE a.requested_by = @user_id::char(26) OR a.bounty_id = ANY(@posted::bpchar[]);

-- name: ListPartyCases :many
-- listMyArbitrations role=party, one page: pending first, then newest first. Pending is what the party's
-- allowed_actions would offer: a statement while the case awaits statements, before due_at, when the party has none
-- (statementAction); an answer to the current round of a mediating case the party has not answered (mediationActions;
-- the applicant of kind bounty is the taker, every other party the poster).
SELECT a.id, a.kind, a.bounty_id, a.claim_id, a.requested_by, a.status, a.due_at, a.created_at,
       ((a.status = 'awaiting_statements' AND a.due_at > @now::timestamptz
         AND NOT EXISTS (SELECT 1 FROM arbitration_statements s WHERE s.arbitration_id = a.id AND s.user_id = @user_id::char(26)))
        OR (a.status = 'mediating'
         AND EXISTS (SELECT 1 FROM arbitration_rounds r WHERE r.arbitration_id = a.id AND r.n = a.round
                     AND (CASE WHEN a.requested_by = @user_id::char(26) THEN r.taker_resp ELSE r.poster_resp END) IS NULL))
       )::boolean AS pending
FROM arbitrations a
WHERE a.requested_by = @user_id::char(26) OR a.bounty_id = ANY(@posted::bpchar[])
ORDER BY pending DESC, a.created_at DESC, a.id DESC
LIMIT @lim OFFSET @off;

-- name: CountPendingCases :one
-- UserMe.pending_as_arbitrator and pending_as_party (module account, CI-C-017 (5)); their sum is
-- pending_arbitrations. The rows of ListArbitratorCases and of ListPartyCases with pending true (the same conditions;
-- TestFR_AC_7_ListMyArbitrations_PendingCount_Integration checks that each count agrees with its list).
SELECT (SELECT count(*) FROM arbitration_members m JOIN arbitrations a ON a.id = m.arbitration_id
        WHERE m.arbitrator_id = @user_id::char(26) AND m.status = 'active' AND m.vote IS NULL AND a.status = 'deciding')::bigint
     AS as_arbitrator,
       (SELECT count(*) FROM arbitrations a
        WHERE (a.requested_by = @user_id::char(26) OR a.bounty_id = ANY(@posted::bpchar[]))
          AND ((a.status = 'awaiting_statements' AND a.due_at > @now::timestamptz
                AND NOT EXISTS (SELECT 1 FROM arbitration_statements s
                                WHERE s.arbitration_id = a.id AND s.user_id = @user_id::char(26)))
               OR (a.status = 'mediating'
                AND EXISTS (SELECT 1 FROM arbitration_rounds r WHERE r.arbitration_id = a.id AND r.n = a.round
                            AND (CASE WHEN a.requested_by = @user_id::char(26) THEN r.taker_resp ELSE r.poster_resp END) IS NULL))))::bigint
     AS as_party;

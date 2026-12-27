-- Reputation (FR-RV-6, FR-RV-7, docs/state-machines.md §8): reputation_events is append-only and
-- user_domain_reputation.score is the sum of a user's events in that domain, floor 0 (ApplyReputation).

-- name: EnsureReputationRow :exec
-- The (user, domain) row at the initial 0, so it can be locked (PRD 13.3: no row = 0).
INSERT INTO user_domain_reputation (id, user_id, domain, score, created_at, updated_at)
VALUES (@id, @user_id, @domain::text, 0, @now, @now)
ON CONFLICT (user_id, domain) DO NOTHING;

-- name: LockReputation :one
-- Serialises every change of one (user, domain): callers lock in ascending (user_id, domain) order.
SELECT score FROM user_domain_reputation WHERE user_id = @user_id AND domain = @domain::text FOR UPDATE;

-- name: InsertReputationEvent :execrows
-- 0 rows = this (user, domain, reason, ref_type, ref_id, verdict_seq) was applied before (uq_reputation_events_dedupe).
INSERT INTO reputation_events (id, user_id, domain, delta, reason, ref_type, ref_id, verdict_seq, created_at)
VALUES (@id, @user_id, @domain::text, @delta, @reason, @ref_type, @ref_id, sqlc.narg(verdict_seq), @now)
ON CONFLICT DO NOTHING;

-- name: SetReputationScore :exec
UPDATE user_domain_reputation SET score = @score, version = version + 1, updated_at = @now
WHERE user_id = @user_id AND domain = @domain::text;

-- name: MarkEventProcessed :execrows
-- A consumer's processed_events row, on the transaction of its effect; 0 rows = the event was handled before.
INSERT INTO processed_events (consumer_group, event_id, processed_at) VALUES (@consumer_group, @event_id, @now)
ON CONFLICT DO NOTHING;

-- name: EligibleReviewers :many
-- Review panel candidates (FR-RV-1, docs/state-machines.md §3 C1): human accounts in good standing with the reviewer
-- switch on and a reputation of at least @min_score in @domain, minus @exclude (the claim's interested parties and
-- earlier recusals). Ascending id, so the result does not depend on the plan.
SELECT u.id
FROM users u
JOIN user_domain_reputation r ON r.user_id = u.id AND r.domain = @domain::text
WHERE u.kind = 'human' AND u.status = 'normal' AND u.is_reviewer AND r.score >= @min_score::integer
  AND NOT (u.id = ANY(@exclude::bpchar[]))
ORDER BY u.id;

-- name: RoundCredits :many
-- What the settlement of a verdict round credited (§8, FR-RV-5): the rows of @reason in round @verdict_seq whose
-- reference is one of @ref_ids of @ref_type. The overturn recompute (§3 C6) reads round n's
-- evidence_supported_verdict (ref claim) and review_agreed (ref review_vote) rows to know whom the overturned verdict
-- credited. reputation_events is append-only, so the answer never changes once the round is settled.
SELECT user_id, ref_id
FROM reputation_events
WHERE reason = @reason AND ref_type = @ref_type AND ref_id = ANY(@ref_ids::bpchar[])
  AND verdict_seq = @verdict_seq::integer
ORDER BY user_id, ref_id;

-- name: HeldEvidenceCredit :many
-- The authors who hold an evidence_supported_verdict credit on claim @claim_id from rounds before @before_seq: more
-- such rows than verdict_overturned_author rows (FR-RV-5, CI-B-021 (7)). A confirming round does not pay them again,
-- and an overturn takes back exactly this credit.
SELECT user_id
FROM reputation_events
WHERE ref_type = 'claim' AND ref_id = @claim_id AND verdict_seq < @before_seq::integer
GROUP BY user_id
HAVING count(*) FILTER (WHERE reason = 'evidence_supported_verdict')
     > count(*) FILTER (WHERE reason = 'verdict_overturned_author')
ORDER BY user_id;

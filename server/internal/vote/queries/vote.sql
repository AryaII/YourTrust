-- Queries of the vote module (votes). Generated into internal/vote/votedb by `make gen`.

-- name: UpsertVote :one
-- One vote per (claim, user, kind) (FR-CL-4, E33): the unique constraint uq_votes decides, so concurrent duplicates
-- leave one row. A different value replaces the old one (a credibility vote may be changed; like and dislike replace
-- each other, CI-O-002); the same value updates
-- nothing and returns no row, so the caller writes no event for it.
INSERT INTO votes AS v (id, claim_id, user_id, kind, value, created_at, updated_at)
VALUES (@id, @claim_id, @user_id, @kind, @value, @now, @now)
ON CONFLICT ON CONSTRAINT uq_votes DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
WHERE v.value <> EXCLUDED.value
RETURNING v.id;

-- name: DeleteLike :execrows
-- removeLike: cancelling a like or a dislike deletes the row of kind like, whatever its value (CI-O-002; migration
-- comment on uq_votes).
DELETE FROM votes WHERE claim_id = @claim_id AND user_id = @user_id AND kind = 'like';

-- name: MyVotes :many
SELECT kind, value FROM votes WHERE claim_id = @claim_id AND user_id = @user_id;

-- name: VoteStats :one
-- ClaimStats from the rows (PostgreSQL is the truth; a Redis counter may cache it later, NFR-CACHE). Uses the
-- claim_id prefix of uq_votes. A vote of kind like has the value like or dislike (CI-O-002, migration 0008), so the
-- two counts filter on the value. participant_count: distinct users with any vote (a like, a dislike or a credibility
-- vote), unchanged by CI-O-002 (CI-C-002 (1)); the like bar is like_count ÷ (like_count + dislike_count). A vote of
-- kind credibility has one of three values (CI-O-003, migration 0009); the credibility bar is each count ÷ their sum.
SELECT count(*) FILTER (WHERE kind = 'like' AND value = 'like')::bigint                   AS like_count,
       count(*) FILTER (WHERE kind = 'like' AND value = 'dislike')::bigint                AS dislike_count,
       count(*) FILTER (WHERE kind = 'credibility' AND value = 'credible')::bigint        AS credible_count,
       count(*) FILTER (WHERE kind = 'credibility' AND value = 'partly_credible')::bigint AS partly_credible_count,
       count(*) FILTER (WHERE kind = 'credibility' AND value = 'not_credible')::bigint    AS not_credible_count,
       count(DISTINCT user_id)::bigint                                                    AS participant_count
FROM votes
WHERE claim_id = @claim_id;

-- name: VoteActivity :many
-- Hot-list job (FR-CL-1): per claim, all vote rows of both kinds (claims.vote_count, CI-B-003 (5)), the rows created
-- since @since (new votes in the window; rows, not vote.cast events, CI-B-003 (6)) and the latest vote write
-- (updated_at: a changed credibility vote is participation too). @every_claim = every claim; otherwise only @claim_ids.
SELECT claim_id,
       count(*)::bigint                                     AS total,
       count(*) FILTER (WHERE created_at >= @since)::bigint AS recent,
       max(updated_at)::timestamptz                         AS last_at
FROM votes
WHERE @every_claim::boolean OR claim_id = ANY(@claim_ids::bpchar[])
GROUP BY claim_id;

-- name: RecentVoters :many
-- The vote part of ClaimSummary.recent_participants (CI-C-010 (3)): the distinct (claim, user) pairs with a vote
-- cast or changed at or after @since (updated_at moves on both, CI-B-009), for a whole page of claims in one query
-- (uq_votes has the claim_id prefix). A removed like has no row any more and does not count.
SELECT DISTINCT claim_id, user_id
FROM votes
WHERE claim_id = ANY(@claim_ids::bpchar[]) AND updated_at >= @since;

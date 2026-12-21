-- Queries of the vote module (votes). Generated into internal/vote/votedb by `make gen`.

-- name: UpsertVote :one
-- One vote per (claim, user, kind) (FR-CL-4, E33): the unique constraint uq_votes decides, so concurrent duplicates
-- leave one row. A different value replaces the old one (a credibility vote may be changed); the same value updates
-- nothing and returns no row, so the caller writes no event for it.
INSERT INTO votes AS v (id, claim_id, user_id, kind, value, created_at, updated_at)
VALUES (@id, @claim_id, @user_id, @kind, @value, @now, @now)
ON CONFLICT ON CONSTRAINT uq_votes DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
WHERE v.value <> EXCLUDED.value
RETURNING v.id;

-- name: DeleteLike :execrows
-- removeLike: cancelling a like deletes the row (migration comment on uq_votes).
DELETE FROM votes WHERE claim_id = @claim_id AND user_id = @user_id AND kind = 'like';

-- name: MyVotes :many
SELECT kind, value FROM votes WHERE claim_id = @claim_id AND user_id = @user_id;

-- name: VoteStats :one
-- ClaimStats from the rows (PostgreSQL is the truth; a Redis counter may cache it later, NFR-CACHE). Uses the
-- claim_id prefix of uq_votes.
SELECT count(*) FILTER (WHERE kind = 'like')::bigint                                AS like_count,
       count(*) FILTER (WHERE kind = 'credibility' AND value = 'credible')::bigint     AS credible_count,
       count(*) FILTER (WHERE kind = 'credibility' AND value = 'not_credible')::bigint AS not_credible_count
FROM votes
WHERE claim_id = @claim_id;

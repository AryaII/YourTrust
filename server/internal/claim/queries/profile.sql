-- name: AuthorCounts :one
-- getUserProfile (FR-AC-7): the public counts of one author, what a visitor can open. claims: created and not folded;
-- evidences: active, on a claim that is not folded. evidences uses idx_evidences_author, claims
-- idx_claims_creator (migration 0016, CI-B-025 (3)).
SELECT
  (SELECT count(*) FROM claims c WHERE c.creator_id = @user_id AND c.status = 'normal')::bigint AS claims,
  (SELECT count(*) FROM evidences e JOIN claims c ON c.id = e.claim_id
   WHERE e.author_id = @user_id AND e.status = 'active' AND c.status = 'normal')::bigint AS evidences;

-- name: ListMyClaims :many
-- listMyClaims (FR-AC-7, CI-B-025 (1)): the caller's own claims, folded ones included, newest first, id breaking
-- ties so paging is stable. idx_claims_creator (creator_id, status, created_at DESC, migration 0016) finds them;
-- status IN (both values) keeps the index usable for the two halves.
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE creator_id = @creator_id AND status IN ('normal', 'folded')
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountMyClaims :one
SELECT count(*) FROM claims WHERE creator_id = @creator_id AND status IN ('normal', 'folded');

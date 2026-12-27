-- name: AuthorCounts :one
-- getUserProfile (FR-AC-7): the public counts of one author, what a visitor can open. claims: created and not folded;
-- evidences: active, on a claim that is not folded. evidences uses idx_evidences_author; claims has no index on
-- creator_id, so the first count scans claims (CI-B-025 (3)).
SELECT
  (SELECT count(*) FROM claims c WHERE c.creator_id = @user_id AND c.status = 'normal')::bigint AS claims,
  (SELECT count(*) FROM evidences e JOIN claims c ON c.id = e.claim_id
   WHERE e.author_id = @user_id AND e.status = 'active' AND c.status = 'normal')::bigint AS evidences;

-- Queries of the claim module (claims, claim_sources). Generated into internal/claim/claimdb by `make gen`.

-- name: InsertClaim :one
INSERT INTO claims (id, title, domain, creator_id, last_activity_at, created_at, updated_at)
VALUES (@id, @title, @domain::text, @creator_id, @now, @now, @now)
RETURNING id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
          hot_score, last_activity_at, created_at;

-- name: InsertClaimSource :execrows
-- Binding is idempotent on (url_hash, claim_id) (E27).
INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by, created_at, updated_at)
VALUES (@id, @claim_id, @url_hash, @url, @bound_by, @now, @now)
ON CONFLICT ON CONSTRAINT uq_claim_sources DO NOTHING;

-- name: CountClaimSources :one
SELECT count(*) FROM claim_sources WHERE claim_id = @claim_id;

-- name: SetSimilarityThreshold :exec
-- Transaction-local, so the `%` operator below (which can use idx_claims_title_trgm) uses config_params
-- lookup.similarity_threshold instead of the server default.
SELECT set_config('pg_trgm.similarity_threshold', @threshold::text, true);

-- name: SearchClaims :many
-- Keyword search (E36: the PostgreSQL path). A title matches when it contains the keyword (pattern is the keyword
-- with LIKE metacharacters escaped) or is trigram-similar to it. Chinese has no word boundaries, so a two-character
-- keyword has no trigram in common with a title that contains it; the substring test covers that case.
-- Order: containing titles first, then similarity, then hot_score, then newest (spec 13.2: relevance, ties by heat).
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (title ILIKE '%' || @pattern::text || '%' OR title % @q::text)
ORDER BY (title ILIKE '%' || @pattern::text || '%') DESC, similarity(title, @q::text) DESC, hot_score DESC,
         created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountSearchClaims :one
SELECT count(*)
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (title ILIKE '%' || @pattern::text || '%' OR title % @q::text);

-- name: LatestClaims :many
-- An empty keyword lists the newest claims (api/openapi.yaml searchClaims: "empty -> latest").
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountLatestClaims :one
SELECT count(*)
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text);

-- name: GetClaimForShare :one
-- Directory.Claim (api.go): FOR SHARE, so a fold that runs at the same time waits until the caller's write (a vote,
-- later a comment or evidence) commits or rolls back, and a write that comes after the fold sees status folded (E34).
SELECT id, creator_id, domain::text AS domain, status FROM claims WHERE id = @id FOR SHARE;

-- name: GetClaim :one
-- getClaim (FR-CL-3): the whole row, no lock (a read-only snapshot).
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at, creator_id
FROM claims
WHERE id = @id;

-- name: CountVisibleComments :one
-- comment_count of getClaim and total of listComments: folded comments are not shown (idx_comments_claim).
SELECT count(*) FROM comments WHERE claim_id = @claim_id AND status = 'visible';

-- name: CountActiveEvidences :one
-- evidence_count of getClaim (idx_evidences_claim).
SELECT count(*) FROM evidences WHERE claim_id = @claim_id AND status = 'active';

-- name: ListVisibleComments :many
-- listComments: newest first (idx_comments_claim), ties by id so pages never overlap.
SELECT id, claim_id, user_id, body, created_at
FROM comments
WHERE claim_id = @claim_id AND status = 'visible'
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: InsertComment :one
INSERT INTO comments (id, claim_id, user_id, body, created_at, updated_at)
VALUES (@id, @claim_id, @user_id, @body, @now, @now)
RETURNING id, claim_id, user_id, body, created_at;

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

-- name: ClaimSourceExists :one
-- bindClaimSource: a confirm of an existing pair is answered without using quota (E27; uq_claim_sources index).
SELECT EXISTS (SELECT 1 FROM claim_sources WHERE url_hash = @url_hash AND claim_id = @claim_id);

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

-- name: InsertEvidence :one
-- createEvidence (FR-CL-5): ck_evidences_source refuses a row with neither a source nor a material (E31, E52).
INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, has_material, created_at, updated_at)
VALUES (@id, @claim_id, @author_id, @stance, @body, sqlc.narg('source_url'), @has_material, @now, @now)
RETURNING id, claim_id, author_id, stance, body, source_url, status, created_at;

-- name: InsertEvidenceMaterial :exec
INSERT INTO evidence_materials (id, evidence_id, object_key, mime, size_bytes, created_at, updated_at)
VALUES (@id, @evidence_id, @object_key, @mime, @size_bytes, @now, @now);

-- name: ListActiveEvidences :many
-- listEvidences: newest first (idx_evidences_claim), ties by id so pages never overlap. Folded evidence is hidden.
SELECT id, claim_id, author_id, stance, body, source_url, status, created_at
FROM evidences
WHERE claim_id = @claim_id AND status = 'active'
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: ListEvidenceMaterials :many
-- The materials of one page of evidence (idx_evidence_materials_evidence), in upload order.
SELECT id, evidence_id, object_key, mime, size_bytes
FROM evidence_materials
WHERE evidence_id = ANY(@evidence_ids::text[])
ORDER BY evidence_id, created_at, id;

-- name: BoundClaimIDs :many
-- lookupClaims (FR-PL-1) exact match: the claims bound to one normalised URL (idx_claim_sources_url_hash). Folded
-- claims stay in the list (ClaimSummariesByIDs filters them on every lookup, E26), so the list can be cached in Redis
-- and changes only when a binding is added; a claim folded or restored later shows correctly at once. The cap only
-- matters for a URL with more than @lim bindings: unfolded claims come first, hottest first, so the 3 shown are
-- never cut off by older or folded ones.
SELECT cs.claim_id
FROM claim_sources cs
JOIN claims c ON c.id = cs.claim_id
WHERE cs.url_hash = @url_hash
ORDER BY (c.status = 'normal') DESC, c.hot_score DESC, cs.created_at DESC, cs.claim_id DESC
LIMIT @lim;

-- name: ClaimSummariesByIDs :many
-- lookupClaims exact match: the normal (not folded, E26) claims among ids, hottest first (spec 13.1 result_type).
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE id = ANY(@ids::text[]) AND status = 'normal'
ORDER BY hot_score DESC, created_at DESC, id DESC
LIMIT @lim;

-- name: SimilarClaims :many
-- lookupClaims similar step (FR-PL-1, E29): every page chunk (a piece of the title or a sentence of the snippet) is
-- matched with `%`, which uses idx_claims_title_trgm (the threshold is set by SetSimilarityThreshold in the same
-- transaction). The first @title_chunks texts come from the page title, the rest from the snippet. A claim matched by
-- several chunks keeps its best score; on a tie the earlier chunk wins, so the title basis beats the snippet.
-- Order: similarity, then hot_score, then newest.
SELECT c.id, c.title, c.domain::text AS domain, c.status, c.verdict_state, c.verdict, c.vote_count, c.evidence_count,
       c.comment_count, c.hot_score, c.last_activity_at, c.created_at, m.sim::float8 AS similarity,
       (m.ord <= @title_chunks::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, similarity(t.title, p.txt) AS sim, p.ord
  FROM unnest(@texts::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
  ) t
  ORDER BY t.id, similarity(t.title, p.txt) DESC, p.ord
) m
JOIN claims c ON c.id = m.id
ORDER BY m.sim DESC, c.hot_score DESC, c.created_at DESC, c.id DESC
LIMIT @lim;

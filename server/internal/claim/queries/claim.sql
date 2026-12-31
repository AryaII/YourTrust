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

-- name: SetStatementTimeout :exec
-- Transaction-local statement_timeout in milliseconds: PGSearcher bounds each fallback statement (CI-O-016).
SELECT set_config('statement_timeout', @ms::text, true);

-- name: SetSimilarityThreshold :exec
-- Transaction-local, so the `%` operator below (which can use idx_claims_title_trgm) uses config_params
-- lookup.similarity_threshold instead of the server default.
SELECT set_config('pg_trgm.similarity_threshold', @threshold::text, true);

-- name: SearchClaims :many
-- Keyword search (E36: the PostgreSQL path). A title matches when it contains the keyword (pattern is the keyword
-- with LIKE metacharacters escaped) or is trigram-similar to it. Chinese has no word boundaries, so a two-character
-- keyword has no trigram in common with a title that contains it; the substring test covers that case.
-- Order: containing titles first, then similarity, then hot_score, then newest (spec 13.2: relevance, ties by heat).
-- @states (nil = every state) is verdict_filter (CI-C-010 (1)), the same condition as the term filter of ESSearcher.
-- total is the number of every match (count(*) OVER (), computed before LIMIT): one scan answers the page and its
-- count (CI-O-016; a keyword of two Chinese characters has no trigram, so that scan reads every claim). A page beyond
-- the last match has no row to carry total: PGSearcher then asks CountSearchClaims.
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at, count(*) OVER () AS total
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (sqlc.narg('states')::text[] IS NULL OR verdict_state = ANY(sqlc.narg('states')::text[]))
  AND (title ILIKE '%' || @pattern::text || '%' OR title % @q::text)
ORDER BY (title ILIKE '%' || @pattern::text || '%') DESC, similarity(title, @q::text) DESC, hot_score DESC,
         created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountSearchClaims :one
-- The total of a SearchClaims page that came back empty at an offset (a page beyond the last match).
SELECT count(*)
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (sqlc.narg('states')::text[] IS NULL OR verdict_state = ANY(sqlc.narg('states')::text[]))
  AND (title ILIKE '%' || @pattern::text || '%' OR title % @q::text);

-- name: LatestClaims :many
-- An empty keyword lists the newest claims (api/openapi.yaml searchClaims: "empty -> latest").
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (sqlc.narg('states')::text[] IS NULL OR verdict_state = ANY(sqlc.narg('states')::text[]))
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountLatestClaims :one
SELECT count(*)
FROM claims
WHERE status = 'normal'
  AND (sqlc.narg('domain')::text IS NULL OR domain::text = sqlc.narg('domain')::text)
  AND (sqlc.narg('states')::text[] IS NULL OR verdict_state = ANY(sqlc.narg('states')::text[]));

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

-- name: ClaimExists :one
-- getClaimEvidenceSnapshot (internal, FR-PL-3): 404 only for an unknown id; a claim in any state is served.
SELECT EXISTS (SELECT 1 FROM claims WHERE id = @claim_id);

-- name: ListEvidenceSnapshot :many
-- getClaimEvidenceSnapshot and the evidence_hash (api/internal.openapi.yaml components.schemas.EvidenceHash): every
-- active evidence item of the claim (folded ones are left out), id ascending in byte order (COLLATE "C", whatever the
-- database collation is). No paging: the hash covers the whole set (idx_evidences_claim).
SELECT id, stance, body, source_url
FROM evidences
WHERE claim_id = @claim_id AND status = 'active'
ORDER BY id COLLATE "C";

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
-- lookupClaims exact match and a getHotClaims page from Redis: the normal (not folded, E26) claims among ids, hottest
-- first (spec 13.1 result_type). bpchar[], not text[]: comparing char(26) with text casts the column and loses the
-- primary-key index (a scan of every claim).
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE id = ANY(@ids::bpchar[]) AND status = 'normal'
ORDER BY hot_score DESC, created_at DESC, id DESC
LIMIT @lim;

-- name: SimilarClaims :many
-- lookupClaims similar step (FR-PL-1, E29): every page chunk (a piece of the title or a sentence of the snippet) is
-- matched with `%`, which uses idx_claims_title_trgm (the threshold is set by SetSimilarityThreshold in the same
-- transaction). The first @title_chunks texts come from the page title, the rest from the snippet. A claim matched by
-- several chunks keeps its best score; on a tie the earlier chunk wins, so the title basis beats the snippet.
-- Order: similarity, then hot_score, then newest. The matched rows carry their columns from the trigram scan: a join
-- back to claims for them was planned as a hash join over a sequential scan of every claim, once per lookup miss
-- (CI-D-017 (4); testdata/explain_similar_claims.sql). Each chunk keeps only its own first @lim rows in the final
-- order before the merge: a claim in the overall first @lim is in the first @lim of every chunk where it reaches its
-- best score (each claim ranked above it there ranks above it overall too), so the answer is the same and the merge
-- sorts at most @lim rows per chunk instead of every match (testdata/explain_similar_two_pass.sql).
SELECT m.id, m.title, m.domain, m.status, m.verdict_state, m.verdict, m.vote_count, m.evidence_count,
       m.comment_count, m.hot_score, m.last_activity_at, m.created_at, m.sim::float8 AS similarity,
       (m.ord <= @title_chunks::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, t.title, t.domain, t.status, t.verdict_state, t.verdict, t.vote_count,
         t.evidence_count, t.comment_count, t.hot_score, t.last_activity_at, t.created_at, t.sim, p.ord
  FROM unnest(@texts::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title, cl.domain::text AS domain, cl.status, cl.verdict_state, cl.verdict, cl.vote_count,
           cl.evidence_count, cl.comment_count, cl.hot_score, cl.last_activity_at, cl.created_at,
           similarity(cl.title, p.txt) AS sim
    FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
    ORDER BY sim DESC, cl.hot_score DESC, cl.created_at DESC, cl.id DESC
    LIMIT @lim
  ) t
  ORDER BY t.id, t.sim DESC, p.ord
) m
ORDER BY m.sim DESC, m.hot_score DESC, m.created_at DESC, m.id DESC
LIMIT @lim;

-- name: HotInputs :many
-- Hot-list job (FR-CL-1): every claim (@every_claim) or the claims in @claim_ids, with the stored derived columns and the
-- comment and evidence activity counted from the rows: visible comments and active evidence only, as getClaim counts
-- them; "recent" = created since @since (the window of the hot formula, spec 13.2). source_last is the newest page
-- binding (claim_sources, idx_claim_sources_claim): binding is participation (CI-B-009 (2)) that moves the last
-- activity but adds nothing to the base of the formula, which counts only new votes, comments and evidence. Without
-- such rows the "last" columns are the claim's created_at (the floor of last_activity_at).
SELECT c.id, c.status, c.created_at, c.vote_count, c.comment_count, c.evidence_count, c.last_activity_at, c.hot_score,
       coalesce(cm.total, 0)::bigint  AS comment_total,
       coalesce(cm.recent, 0)::bigint AS comment_recent,
       coalesce(cm.last_at, c.created_at)::timestamptz AS comment_last,
       coalesce(ev.total, 0)::bigint  AS evidence_total,
       coalesce(ev.recent, 0)::bigint AS evidence_recent,
       coalesce(ev.last_at, c.created_at)::timestamptz AS evidence_last,
       coalesce(src.last_at, c.created_at)::timestamptz AS source_last
FROM claims c
LEFT JOIN (SELECT k.claim_id, count(*) AS total, count(*) FILTER (WHERE k.created_at >= @since) AS recent,
                  max(k.created_at) AS last_at
           FROM comments k
           WHERE k.status = 'visible' AND (@every_claim::boolean OR k.claim_id = ANY(@claim_ids::bpchar[]))
           GROUP BY k.claim_id) cm ON cm.claim_id = c.id
LEFT JOIN (SELECT e.claim_id, count(*) AS total, count(*) FILTER (WHERE e.created_at >= @since) AS recent,
                  max(e.created_at) AS last_at
           FROM evidences e
           WHERE e.status = 'active' AND (@every_claim::boolean OR e.claim_id = ANY(@claim_ids::bpchar[]))
           GROUP BY e.claim_id) ev ON ev.claim_id = c.id
LEFT JOIN (SELECT s.claim_id, max(s.created_at) AS last_at
           FROM claim_sources s
           WHERE @every_claim::boolean OR s.claim_id = ANY(@claim_ids::bpchar[])
           GROUP BY s.claim_id) src ON src.claim_id = c.id
WHERE @every_claim::boolean OR c.id = ANY(@claim_ids::bpchar[])
ORDER BY c.id;

-- name: UpdateHotColumns :execrows
-- Writes the recomputed derived columns of a batch of claims (hot_score, the three counters, last_activity_at). Only
-- these columns: status, version and updated_at belong to the claim's own state changes (a fold must not see a
-- version bump from a projection). The caller passes only rows whose values changed.
UPDATE claims c
SET hot_score = u.hot_score, vote_count = u.vote_count, comment_count = u.comment_count,
    evidence_count = u.evidence_count, last_activity_at = u.last_activity_at
FROM (SELECT unnest(@ids::bpchar[]) AS id, unnest(@hot_scores::float8[]) AS hot_score,
             unnest(@vote_counts::int4[]) AS vote_count, unnest(@comment_counts::int4[]) AS comment_count,
             unnest(@evidence_counts::int4[]) AS evidence_count,
             unnest(@last_activity::timestamptz[]) AS last_activity_at) u
WHERE c.id = u.id;

-- name: HotClaims :many
-- getHotClaims from PostgreSQL (E35: Redis down or the ZSET not built) and the source of the Redis ZSET: normal
-- claims by hot_score, then newest (conventions §5; idx_claims_hot). The caller keeps @off + @lim within hot.top_n.
SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count, comment_count,
       hot_score, last_activity_at, created_at
FROM claims
WHERE status = 'normal'
ORDER BY hot_score DESC, created_at DESC, id DESC
OFFSET @off LIMIT @lim;

-- name: CountHotClaims :one
-- total of getHotClaims from PostgreSQL: the normal claims, at most @top (the list holds hot.top_n claims only).
SELECT count(*) FROM (SELECT 1 FROM claims WHERE status = 'normal' LIMIT @top) t;

-- name: HotClaimsFiltered :many
-- getHotClaims with verdict_filter (CI-C-010 (1)) from PostgreSQL (E35): the hot list is the top @top normal claims;
-- it is filtered by verdict_state before paging, so the pages are those of the filtered list.
SELECT t.id, t.title, t.domain, t.status, t.verdict_state, t.verdict, t.vote_count, t.evidence_count, t.comment_count,
       t.hot_score, t.last_activity_at, t.created_at
FROM (SELECT id, title, domain::text AS domain, status, verdict_state, verdict, vote_count, evidence_count,
             comment_count, hot_score, last_activity_at, created_at
      FROM claims
      WHERE status = 'normal'
      ORDER BY hot_score DESC, created_at DESC, id DESC
      LIMIT @top) t
WHERE t.verdict_state = ANY(@states::text[])
ORDER BY t.hot_score DESC, t.created_at DESC, t.id DESC
OFFSET @off LIMIT @lim;

-- name: CountHotClaimsFiltered :one
-- total of getHotClaims with verdict_filter from PostgreSQL: the claims of the top @top whose state is in @states.
SELECT count(*)
FROM (SELECT verdict_state FROM claims WHERE status = 'normal' ORDER BY hot_score DESC, created_at DESC, id DESC
      LIMIT @top) t
WHERE t.verdict_state = ANY(@states::text[]);

-- name: SourceCounts :many
-- ClaimSummary.sources_count (CI-C-010 (2)) of a whole page in one query: the bound pages per claim, the number
-- getClaim shows as ClaimDetail.sources_count (idx_claim_sources_claim). A claim without a binding is absent.
SELECT claim_id, count(*)::bigint AS n
FROM claim_sources
WHERE claim_id = ANY(@claim_ids::bpchar[])
GROUP BY claim_id;

-- name: RecentEvidenceCounts :many
-- ClaimSummary.recent_evidence (CI-C-010 (3)) of a whole page in one query: active evidence created at or after
-- @since (now − 24 h, a rolling window). A claim without such evidence is absent.
SELECT claim_id, count(*)::bigint AS n
FROM evidences
WHERE claim_id = ANY(@claim_ids::bpchar[]) AND status = 'active' AND created_at >= @since
GROUP BY claim_id;

-- name: RecentClaimParticipants :many
-- The claim module's part of ClaimSummary.recent_participants (CI-C-010 (3)): the distinct (claim, user) pairs of
-- visible comments and active evidence created at or after @since, for a whole page in one query. Folded comments and
-- evidence are not participation (CI-B-009). The voters come from module vote (Votes.RecentVoters); the caller merges
-- the two sets per claim.
SELECT k.claim_id, k.user_id
FROM comments k
WHERE k.claim_id = ANY(@claim_ids::bpchar[]) AND k.status = 'visible' AND k.created_at >= @since::timestamptz
UNION
SELECT e.claim_id, e.author_id
FROM evidences e
WHERE e.claim_id = ANY(@claim_ids::bpchar[]) AND e.status = 'active' AND e.created_at >= @since::timestamptz;


-- name: LockClaimForReview :one
-- Verdicts.Lock (api.go): FOR NO KEY UPDATE, because the caller then changes verdict_state (C1, C2, C3). It is taken
-- in its own transaction, never in one that already holds the FOR SHARE lock of Directory.Claim (40P01).
SELECT id, creator_id, domain::text AS domain, status, verdict_state, verdict, verdict_seq, version, due_at
FROM claims WHERE id = @id FOR NO KEY UPDATE;

-- name: PeekClaimForReview :one
-- claim.Peek (api.go): the creator and the verdict without a lock, for module review's read-only exports to module
-- arbitration (CI-A-027 (1)).
SELECT id, creator_id, verdict_state, verdict FROM claims WHERE id = @id;

-- name: FirstActiveEvidenceAfter :many
-- C8 and C9 with the acceptance time (CI-B-020 (6)): the oldest active item created after @after (the deciding
-- panel's close) and at or before @until (the arbitration's acceptance). Empty when there is none.
SELECT created_at FROM evidences
WHERE claim_id = @claim_id AND status = 'active' AND created_at > @after AND created_at <= @until
ORDER BY created_at, id
LIMIT 1;

-- name: ClaimEvidenceAuthors :many
-- The authors of every evidence item of the claim, folded or not: they have an interest in the claim and are never
-- its reviewers (PRD FR-RV-1, CI-B-017).
SELECT DISTINCT author_id FROM evidences WHERE claim_id = @claim_id ORDER BY author_id;

-- name: ClaimActiveEvidence :one
-- The entry condition of C1: the number of active evidence items and the time of the newest one (zero time when none).
SELECT count(*)::bigint AS n,
       COALESCE(max(created_at), 'epoch'::timestamptz)::timestamptz AS latest
FROM evidences WHERE claim_id = @claim_id AND status = 'active';

-- name: ClaimActiveEvidenceSources :many
-- Independent evidence of C1 (CI-B-018): author and source link of every active item. The links are normalised in Go
-- (lookup.NormalizeURL with lookup.strip_params), so the distinct counts are taken there.
SELECT id, author_id, source_url FROM evidences WHERE claim_id = @claim_id AND status = 'active' ORDER BY id;

-- name: UpdateVerdictState :execrows
-- One transition of docs/state-machines.md §3: the state condition and the version read under the lock are in WHERE
-- (rule 2); 0 rows = an illegal or lost transition, nothing written. version + 1 tells es-indexer-claims to reindex.
-- @next_round opens the next verdict round (C6: verdict_seq + 1, FR-RV-5); every other transition keeps verdict_seq.
UPDATE claims
SET verdict_state = @to_state, verdict = sqlc.narg('verdict'), due_at = sqlc.narg('due_at'),
    verdict_seq = verdict_seq + CASE WHEN @next_round::boolean THEN 1 ELSE 0 END,
    version = version + 1, updated_at = @now
WHERE id = @id AND verdict_state = @from_state AND version = @version;

-- name: ReviewEntryCandidates :many
-- The review entry scan (C1): normal claims without a verdict whose active evidence has at least @min_evidence distinct
-- authors and at least @min_evidence distinct raw sources (the link as stored, or the item itself when it has no
-- link), the newest evidence first. That is a necessary condition only: normalisation can merge two raw links, so the
-- review module checks the exact rule (Verdicts.Independent, CI-B-018) under the claim lock, and also skips a claim
-- whose evidence is not newer than its last closed panel. Keyset paging on (latest, id) descending: a run continues
-- after the cursor of the previous one, so claims that are always skipped cannot starve the others.
SELECT c.id, ev.latest::timestamptz AS latest
FROM claims c
JOIN LATERAL (SELECT count(DISTINCT e.author_id) AS authors,
                     count(DISTINCT COALESCE(e.source_url, 'material:' || e.id)) AS sources,
                     max(e.created_at) AS latest
              FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active') ev ON true
WHERE c.status = 'normal' AND c.verdict_state = 'no_verdict'
  AND ev.authors >= @min_evidence::bigint AND ev.sources >= @min_evidence::bigint
  AND (sqlc.narg('after_latest')::timestamptz IS NULL
       OR (ev.latest, c.id) < (sqlc.narg('after_latest')::timestamptz, sqlc.narg('after_id')::bpchar))
ORDER BY ev.latest DESC, c.id DESC
LIMIT @lim;

-- name: ActiveEvidenceCounts :many
-- ReviewTask.evidence_count of a whole page in one query: active evidence per claim. A claim without any is absent.
SELECT claim_id, count(*)::bigint AS n
FROM evidences
WHERE claim_id = ANY(@claim_ids::bpchar[]) AND status = 'active'
GROUP BY claim_id;

-- name: ObservationDue :many
-- The observation scan (C4, FR-RV-4): provisional claims whose 48 h observation has ended (due_at <= @now; a claim
-- whose observation is paused by a review arbitration has due_at NULL and is never listed, C7). Oldest deadline first,
-- keyset paging on (due_at, id) so claims skipped every run (new evidence waiting for C5) cannot starve the others. No
-- lock: the scan locks each claim in its own transaction (TryLockClaimForReview).
SELECT id, due_at::timestamptz AS due_at
FROM claims
WHERE verdict_state = 'provisional' AND due_at IS NOT NULL AND due_at <= @now::timestamptz
  AND (sqlc.narg('after_due')::timestamptz IS NULL
       OR (due_at, id) > (sqlc.narg('after_due')::timestamptz, sqlc.narg('after_id')::bpchar))
ORDER BY due_at, id
LIMIT @lim;

-- name: TryLockClaimForReview :many
-- Verdicts.TryLock: LockClaimForReview for a scan, with SKIP LOCKED (docs/state-machines.md §0 rule 3): a claim that
-- another transaction holds is left for the next run. No row = unknown or locked. :many so "locked" is an empty
-- result rather than an error.
SELECT id, creator_id, domain::text AS domain, status, verdict_state, verdict, verdict_seq, version, due_at
FROM claims WHERE id = @id FOR NO KEY UPDATE SKIP LOCKED;

-- name: ActiveEvidenceAfter :one
-- C4's "no new evidence" (FR-RV-4): active items created during the current observation, after @after (its start)
-- and at or before @until (its end, due_at). An item that arrives after the end, before the scan ran, does not stop C4
-- and is not settled either (SettlementEvidence has the same cut-off).
SELECT count(*)::bigint FROM evidences
WHERE claim_id = @claim_id AND status = 'active' AND created_at > @after AND created_at <= @until;

-- name: LockClaimForSettlement :one
-- The reputation settlement (§8, FR-RV-4) reads the verdict it settles under FOR SHARE: a transition of the claim
-- (FOR NO KEY UPDATE) waits until the settlement commits, and two settlements of one claim run side by side.
SELECT id, domain::text AS domain, verdict_state, verdict, verdict_seq, due_at
FROM claims WHERE id = @id FOR SHARE;

-- name: SettlementEvidence :many
-- The evidence a settlement judges (§8 evidence_supported_verdict): active items created at or before @cutoff (the
-- end of the observation that made the verdict final), oldest first.
SELECT id, author_id, stance, created_at FROM evidences
WHERE claim_id = @claim_id AND status = 'active' AND created_at <= @cutoff
ORDER BY created_at, id;

-- The reopen scan (C5, C6; FR-RV-5) lists normal claims with new active evidence after their verdict, oldest due_at
-- first, keyset paging on (due_at, id) so claims skipped every run (too few reviewers) cannot starve the others. Only
-- items created at or before the scan's clock @now count. No lock: the review module locks each claim in its own
-- transaction and checks again. Two halves, merged by claim.ReopenCandidates (CI-B-021 (9)): each walks its own
-- partial index (idx_claims_provisional_due, idx_claims_final_due) in (due_at, id) order and stops at @lim, where the
-- single query with an OR had to probe the evidence of every final claim before sorting (testdata/
-- explain_reopen_candidates.sql: 251 ms against 39 + 44 ms for the first page at 50 000 final claims).

-- name: ReopenProvisional :many
-- C5: an item created during the current observation (after due_at - @observation_hours, at or before due_at); a
-- claim whose observation is paused by a review arbitration has due_at NULL and is never listed (C5 is suppressed,
-- CI-021).
SELECT c.id, c.due_at::timestamptz AS due_at
FROM claims c
WHERE c.verdict_state = 'provisional' AND c.status = 'normal' AND c.due_at IS NOT NULL
  AND EXISTS (SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active'
                AND e.created_at > c.due_at - make_interval(hours => @observation_hours::integer)
                AND e.created_at <= c.due_at AND e.created_at <= @now::timestamptz)
  AND (sqlc.narg('after_due')::timestamptz IS NULL
       OR (c.due_at, c.id) > (sqlc.narg('after_due')::timestamptz, sqlc.narg('after_id')::bpchar))
ORDER BY c.due_at, c.id
LIMIT @lim;

-- name: ReopenFinal :many
-- C6: an item created after due_at (the cut-off of the evidence the final verdict judged).
SELECT c.id, c.due_at::timestamptz AS due_at
FROM claims c
WHERE c.verdict_state = 'final' AND c.status = 'normal' AND c.due_at IS NOT NULL
  AND EXISTS (SELECT 1 FROM evidences e WHERE e.claim_id = c.id AND e.status = 'active' AND e.created_at > c.due_at
                AND e.created_at <= @now::timestamptz)
  AND (sqlc.narg('after_due')::timestamptz IS NULL
       OR (c.due_at, c.id) > (sqlc.narg('after_due')::timestamptz, sqlc.narg('after_id')::bpchar))
ORDER BY c.due_at, c.id
LIMIT @lim;

-- name: SetVerdictDue :execrows
-- C7 and C8 (docs/state-machines.md §3): only due_at changes (observation paused, or restarted); the state and the
-- version read under the lock are in WHERE; version + 1.
UPDATE claims SET due_at = sqlc.narg('due_at'), version = version + 1, updated_at = @now
WHERE id = @id AND verdict_state = @state AND version = @version;

-- name: ReferencedEvidenceMaterialKeys :many
-- Which of keys an evidence material refers to (any evidence status, folded included), for the clean-up job of unused
-- uploads (CI-O-012 (3)). One statement for the whole list, read by the unique index uq_evidence_materials_object_key.
SELECT object_key FROM evidence_materials WHERE object_key = ANY(@keys::text[]);

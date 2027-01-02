# internal/claim — claims, claim page, comments, keyword search, hot list (agent B)

Contracts: PRD 3.2 / 8.1 / 13.2 (FR-CL-1, FR-CL-2, FR-CL-3, E30, E34, E35, E36), `docs/conventions.md` §5 (paging), §6 (idempotency),
§7 (guests, bans), `api/openapi.yaml` tag `claims`, `events/schemas/domain-events.v1.json` (`claim.created`,
`claim.source_bound`, `comment.created`).
Tables owned here: `claims`, `claim_sources`, `comments`. Queries: `queries/claim.sql` → `claimdb` (sqlc).

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `searchClaims` | `GET /api/v1/claims` | `gates.Optional()` (CI-A-014 (1)): guests allowed, a token that is sent but bad → 401, a logged-in caller counts against `ratelimit.user_per_minute`; the result does not depend on the caller. `q` trimmed, ≤ 100 characters; empty → newest. `domain`, `verdict_filter` (CI-C-010 (1): `open` = `no_verdict` or `in_review`, `provisional`, `final`; absent = every state; anything else 400; a terms filter in ES and the same condition in SQL, `total` counts the filtered list), `page`, `page_size` (≤ 50), depth `page × page_size` ≤ 10 000. Folded claims never appear. Items carry the three counts (below) |
| `getHotClaims` | `GET /api/v1/claims/hot` | FR-CL-1. `gates.Optional()`: guests allowed, a token that is sent but bad → 401. `page` (default 1; not a positive integer → 400); `hot.page_size` (20) per page, `hot.top_n` (100) in all, a page past the list is empty (conventions §5). Order `hot_score DESC`, then newest. `total` = claims in the list. Redis ZSET first; Redis down, absent or the ZSET empty → `claims.hot_score` (E35). `verdict_filter` (CI-C-010 (1), values as `searchClaims`) filters the list of at most `hot.top_n` claims **before** paging: from Redis the whole ZSET is read and its rows loaded in one query, from PostgreSQL the filter runs on the top `hot.top_n` in SQL; `total` and the pages are those of the filtered list, a folded claim is in neither (the unfiltered Redis `total` is `min(ZCARD, hot.top_n)` and still counts a claim folded since the last run, as before). The filtered Redis path reads all `hot.top_n` rows per request, uncached: fine at 100; if `hot.top_n` is ever raised near 1000, filter on `id, verdict_state` first and load only the page. Items carry the three counts (below). 200 `ClaimPage` |
| `createClaim` | `POST /api/v1/claims` | `gates.Active()` (banned → 403 `ACCOUNT_BANNED`), `Idempotency-Key`. Title trimmed, 5–120 characters, no control characters; `domain` from the 9 codes; `source_url` optional (normalised with `lookup.NormalizeURL`); `via` optional, default `web` (CI-B-001). 201 `ClaimDetail` |
| `getClaim` | `GET /api/v1/claims/{claim_id}` | `gates.Optional()`: guests allowed, a token that is sent but bad → 401. Malformed or unknown id → 404. A folded claim is shown to its author only (PRD 13 "仅作者和后台"); others get 404. `my_favourite_id` (FR-CL-7): the caller's favourite of the claim, one indexed read on the pool after the cached part; null for guests and when not saved. 200 `ClaimDetail` |
| `getAiSummary` | `GET /api/v1/claims/{claim_id}/ai-summary` | FR-PL-3 server side (`summary.go`). `gates.Required()` (login-only read; guest → 401). Malformed or unknown id → 404; a folded claim only for its creator (as `getClaim`). Only a caller with a credibility vote, or the creator (CI-C-003 (3)), may read it; anyone else → 403 `VOTE_REQUIRED_FOR_SUMMARY` with no summary (E58). 200 `AiSummary` when a summary of the claim's **current** `evidence_hash` is stored (`ai_summary_tasks`); otherwise reading requests one (one `ai.summary_requested`; at most one live task per claim and hash) and the answer is 503 `AI_UNAVAILABLE` + `Retry-After` (10 s while it is being made; the seconds left after a failure) (E57, CI-B-013 (2)(3)). The summary is not in Redis; the visibility check reads the claim-page cache (`claim_page`). `Cache-Control: private, no-store`. `ClaimDetail.ai_summary_available` is true for exactly these callers |
| `listComments` | `GET /api/v1/claims/{claim_id}/comments` | `gates.Optional()`. Visible comments, newest first (`created_at DESC, id DESC`); `page`, `page_size` (≤ 50), depth ≤ 10 000; folded comments hidden; same 404 rules as `getClaim` |
| `bindClaimSource` | `POST /api/v1/claims/{claim_id}/sources` | FR-PL-5; contract tag `lookup`, served here because this module owns `claim_sources`. `gates.Active()` (guest → 401, E14; banned → 403). No `Idempotency-Key`: the natural key `(url_hash, claim_id)` makes it idempotent (E27). `url` required, ≤ 2048 characters, http(s), normalised with `lookup.NormalizeURL` and `lookup.strip_params`; `via` `manual`/`ai`; `candidate_rank` optional 1–5 (both checked, not stored). Unknown or malformed claim 404; folded claim 409 `CLAIM_FOLDED` for its author, 404 for others. `lookup.bind_per_hour` (20) confirms per user in any hour, the 21st is 429 `BIND_RATE_LIMITED` + `Retry-After` (E28). 200 `BindSourceResponse` (`bound` always true) |
| `createComment` | `POST /api/v1/claims/{claim_id}/comments` | `gates.Active()`, `Idempotency-Key`. Body trimmed, 1–500 characters, `\r\n` → `\n`, line break and tab allowed, other control characters and bidi overrides/isolates refused, a body of only white space or invisible format characters (U+200B…) counts as empty. Malformed or unknown claim 404 (conventions §1); folded claim: 409 `CLAIM_FOLDED` (E34) for its author, 404 for anyone else (same as `getClaim`). AI accounts may comment. More than `ratelimit.comment_per_user_per_minute` (10) executed comments of one user in any 60 s → 429 `RATE_LIMITED` + `Retry-After` (NFR-SEC; applied inside the idempotency function, so replays never count). 201 `Comment` |
| `listFavourites` | `GET /api/v1/favourites` | FR-CL-7 (`favourite.go`). `gates.Required()` (guest → 401). The caller's rows only, newest first (`created_at DESC, id DESC`); `page`, `page_size` (≤ 50); `total` counted; an empty list is `[]`. A target folded or cancelled after it was saved stays listed. `title` (CI-B-023 (4)): a claim row the claim's title, a bounty row the title of the bounty's claim (`BountyChecker.BountyClaims` on the read's transaction; `cmd/api` answers it with one `bounty.ClaimIDsOf` call, a bounty in any state, so every bounty row has a title, CI-B-027); a folded claim's title only for its creator (`getClaim`'s rule). Two extra reads per page, whatever its size. 200 `FavouritePage` |
| `addFavourite` | `POST /api/v1/favourites` | FR-CL-7. `gates.Active()`, `Idempotency-Key`. `target_type` `claim`/`bounty`, `target_id` a ULID (400 otherwise). A claim must be visible to the caller (`getClaim`'s rule; locked `FOR SHARE` until the commit); a bounty must exist, in any state (`BountyChecker`; `cmd/api` passes `claimBounties`: `bounty.TakerOf` for the check, `bounty.ClaimIDsOf` for the titles); otherwise 400 on `target_id`, rule `exists` (no 404 is declared, CI-B-023 (1)). An already saved target answers 201 with the first row: one row per `(user, target)` (`uq_favourites`, `ON CONFLICT DO NOTHING`, then read). 201 `Favourite` |
| `removeFavourite` | `DELETE /api/v1/favourites/{favourite_id}` | FR-CL-7. `gates.Active()`. Deletes only the caller's row; unknown, already removed, another user's or malformed → 404, one answer (CI-B-023 (3)). 200 `Ok` |
| `listMyClaims` | `GET /api/v1/me/claims` | FR-AC-7 (`mine.go`, CI-B-025 (1)). `gates.Required()` (guest → 401; a banned author may read). The caller's own claims, folded ones included (`status: folded`), newest first (`created_at DESC, id DESC`); `page`, `page_size` (≤ 50); page and `total` from one read-only snapshot; like and credibility counts filled after it, as `searchClaims`. `idx_claims_creator` (migration 0016) finds them: `testdata/explain_my_claims.sql` has the plans, `docs/perf/entries/20261228-b-content-my-claims-index.md` the numbers. 200 `ClaimPage` |

## How it works

- **Verdict state for module review** (`api.go`, FR-RV-1): `Verdicts.Lock` reads a claim with its evidence facts
  (active count, newest active evidence time, every evidence author) and locks the row `FOR NO KEY UPDATE`;
  `Verdicts.Transition` applies one §3 transition (state and `version` in `WHERE`, `version + 1`) with its
  `claim.status_changed` outbox row on the caller's transaction, 0 rows → `ErrVerdictConflict`.
  `ReviewEntryCandidates` and `ActiveEvidenceCounts` serve the review entry scan and `ReviewTask.evidence_count`.
  FR-RV-4: `Verdicts.TryLock` (the same with `SKIP LOCKED`, for the observation scan), `ActiveEvidenceAfter` (C4's "no
  new evidence"), `SetDue` (C7, C8: only `due_at`, `version + 1`, no event), `Settle` (the claim `FOR SHARE` with the
  active evidence created up to `due_at`, for the reputation settlement) and `ObservationDue` (provisional claims past
  `due_at`, keyset cursor; `due_at` NULL is never listed). `ReviewClaim.DueAt` carries `claims.due_at`.
  FR-RV-5: `VerdictChange.NextRound` (C6: `verdict_seq + 1` in the same `UPDATE`), `SettlementItem.CreatedAt` (the
  overturn rule's "created after the overturned verdict"), `ReopenCandidates` (C5/C6 scan: provisional claims with an
  item inside the observation, final ones with an item after `due_at`, only items up to the scan's clock). Since
  CI-B-021 (9) the scan reads two halves (`ReopenProvisional`, `ReopenFinal`), each at most `limit` after the cursor
  along its partial index (`idx_claims_provisional_due`, `idx_claims_final_due` of migration 0014), and merges them
  (`mergeByDue`); the cursor and the order are the single query's. Measured with
  `testdata/explain_reopen_candidates.sql`: `docs/perf/entries/20261227-b-content-reopen-scan.md`.
  `createEvidence` calls `Deps.Reviews.AfterEvidence` (module review, wired in `cmd/api`) **after** its commit, also on
  a replay; never inside the evidence transaction, which holds the claim's `FOR SHARE` lock (40P01). It never fails the
  answer. See `internal/review/README.md`.
- **Search** (`search.go`): `Searcher` interface. `PGSearcher` (the M2 path) matches a title that **contains** the
  keyword (`ILIKE`, with `%`, `_` and `\` escaped) **or** is trigram-similar to it (`title % q`, index
  `idx_claims_title_trgm`). Order: containing titles first, then `similarity`, then `hot_score`, then newest. The
  threshold is `config_params lookup.similarity_threshold`, set with `set_config(..., true)` inside one read-only
  transaction, so it never leaks to another request on the same pooled connection. Why both tests: Chinese has no word
  boundaries, so a two-character keyword shares no trigram with a title that contains it.
- **Elasticsearch** (`es.go`, NFR-ES, architecture §7): `ESSearcher` is the primary searcher (`cmd/api/search.go`
  builds it from `YT_ES_URL`). Alias `<ns>_yt_claims` → one concrete index `<alias>_v<n>`. Mapping (`dynamic:
  strict`): `title` indexed with `ik_max_word`, searched with `ik_smart`; `id`, `domain`, `status`, `verdict_state`
  keyword; `created_at` date. Query: `match` on the title with `minimum_should_match: 2<75%` (one or two words: all
  must match; three or more: 75%), an exact phrase ranks higher, filters `status=normal` and the domain; ties newest
  first, then id. ES returns **ids only** (`_source: false`); the rows come from PostgreSQL (`ClaimSummariesByIDs`),
  so counters, fold status and verdict are never stale (a claim folded since it was indexed is left out at once;
  `total` is ES's count, so it can be one too high for up to the indexing delay). An empty keyword (newest claims) or
  a one-character keyword (IK does not index single characters reliably) answer `ErrSearchNotApplicable` and go to
  `PGSearcher` without a warning. The ES request is bounded to 500 ms and reading the rows to 1 s, each with its own
  budget (CI-O-016: with one shared budget, a wait for a pool connection used ES's time and looked like ES failing).
- **Index writes**: only fields that change together with `claims.version` are indexed (title and domain never change;
  status and verdict state change only in the claim's own state changes, which bump `version`). Every write uses
  `version_type=external` with `claims.version`: an older or equal version is refused by ES (`Stale`, not an error),
  so a slow rebuild or a redelivered event never overwrites newer data. Writes to the alias use `require_alias=true`:
  a missing alias is an error, never an auto-created index with a guessed mapping. `EnsureAlias` creates
  `<alias>_v1` with the alias when there is none (safe to race: the second create is `resource_already_exists`).
- **Indexer** (`cmd/worker/es_claims_job.go`, group `es-indexer-claims` on `claim.events`): for `claim.created`,
  `claim.status_changed`, `claim.folded`, `claim.restored`, `evidence.submitted` (the list of `events/topics.yaml`,
  checked by a test) it reads the claim **row** and writes the whole document; it does not copy fields from the
  event, so event order does not matter. No `processed_events` row: the versioned overwrite is idempotent by itself
  (architecture §8) and there is no database transaction to put one in. ES down → transient error, the consumer
  retries and does not commit, the partition waits, nothing is lost. Unknown claim, malformed event, or an ES answer
  that can never succeed (`ESPermanent`: a 4xx other than 404, 408, 409, 429, e.g. a mapping refusal) → permanent
  (logged at ERROR, skipped; `make es-reindex` repairs after the fix).
- **Rebuild** (`ESIndex.Rebuild`, `make es-reindex` = `worker reindex-claims`): create `<alias>_v<unix ms>`, bulk-load
  every claim from PostgreSQL in id order (500 per request), refresh, move the alias in **one** `_aliases` call
  (remove it from every `<alias>_v*` index with `must_exist: false`, add it to the new one: zero downtime, and an
  `<alias>_v1` that the indexer's `EnsureAlias` created during the load cannot leave the alias on two indices with no
  write index), then a catch-up pass rewrites every claim updated since 2 minutes before the start (the indexer kept
  writing to the old index meanwhile; external versions make the overlap safe), delete every other `<alias>_v*` index
  (also leftovers of a rebuild that failed after its swap), compare the counts (the command fails when PostgreSQL and
  ES differ). If the swap's answer is lost, the new index is deleted only when the alias does not point at it. Two
  rebuilds at once are not supported. It is also the way to change the mapping. Measured on the a2 namespace: 30 921 claims in about 2.5 s.
- **E36**: `FallbackSearcher{Primary, Fallback, Breaker}`. When `Primary` is absent or fails, `PGSearcher` answers and
  a warning is logged; the `Breaker` then sends searches straight to PostgreSQL for 10 s, so a hanging ES costs one
  timeout per 10 s instead of one per request. A cancelled request returns its context error without tripping (a
  client cancelling requests must not turn ES off for everyone), and a PostgreSQL error while reading the hits' rows
  (`ErrSearchDatabase`) is returned without tripping and without pg_trgm: the database is what failed, and pg_trgm
  would ask it for more (CI-O-016). A row read that ran out of its 1 s (a busy pool) answers 503 like a full fallback;
  any other database error is a 500.
- **The fallback cannot take the pool** (CI-O-016, NFR-PERF): a keyword search in `PGSearcher` runs inside a gate of
  `MaxFallbackSearches` (4) places per process; a request that finds it full answers at once with 503 `SERVICE_UNAVAILABLE`,
  `Retry-After: 1` (`ErrSearchBusy`; CI-B-035 (1): the server cannot take it now, so not 429, which is the rate limit
  only; 503 is a common code, CI-A-034 (1)), it never queues for a connection.
  Each run has `DefaultFallbackTimeout` (2 s) for its connection wait and statements, and each statement a
  transaction-local `statement_timeout` of 1 s; running out of either is also 503. A one-character keyword goes to
  `PGSearcher` even when ES is up (`ErrSearchNotApplicable`) and is a full scan too, so it passes the same gate. The
  newest-claims list (no keyword) passes without the gate and without the timeout: its page is an index scan and its
  count a sequential scan of 13.5 ms at 172 560 claims (34 times cheaper than one two-character search; a follow-up if
  it ever matters). The rollback of a search transaction runs on its own short context, so a timed-out search returns
  its connection to the pool instead of having it closed. The page carries its total (`count(*) OVER ()`), so one scan
  answers both; `CountSearchClaims` runs only for a page beyond the last match. Why it matters: a keyword of two
  Chinese characters (six of the eight S1 words) has no trigram, so `ILIKE '%疫苗%'` cannot use
  `idx_claims_title_trgm` and reads every claim (about 0.4 s at 170 000 claims; `testdata/explain_search_claims.sql`).
  On a pool of 8 with every search slow, getClaim and the newest list still answer
  (`TestNfrPerf_SearchFallbackKeepsPoolForOtherRoutes_Integration`; without the gate they all failed at 1 s).
- **Not on ES**: the similar step of `lookupClaims` (FR-PL-1) stays on pg_trgm: it needs a similarity score against
  the threshold `lookup.similarity_threshold` and the `basis` (title or snippet); BM25 scores are not comparable with a
  fixed threshold. Admin, ticket and audit search (FR-AD-3) are postponed with the admin console.
- **E30**: not refused on the server. The client searches the draft title before submitting; similar claims rank first.
- **Create** (`service.go`): validation runs inside the idempotency run (a replay returns the stored 201). In one
  transaction: `claims` row, `claim.created` outbox row, then (with `source_url`) `claim_sources` row
  (`ON CONFLICT DO NOTHING`, `bound_by` = creator) and `claim.source_bound` outbox row, then the creator's nickname
  through `UserDirectory` on the same transaction. `config_params` are read before the transaction (AGENTS.md §8).
  The handler calls `idempotency.Run` itself (not `Handle`): after a fresh, committed run with `source_url` it
  invalidates the lookup cache of that URL (`lookup.ForgetURL`, on a context the client cannot cancel, 500 ms) before
  it writes the 201, so the side panel finds the new claim at once (FR-PL-1). After every fresh, committed run it
  also calls `lookup.ForgetSimilar` (same context rules), so a page whose similar answer is cached finds the new
  claim as a candidate on its next lookup (`TestFR_PL_1_SimilarCacheNewClaim_Integration`; `internal/lookup/README.md`).
- **Lookup reads** (`lookup.go`, FR-PL-1): `LookupReader` implements `lookup.Claims` for module lookup, which may not
  read this module's tables: the claim ids bound to a `url_hash` (`BoundClaimIDs`), the not-folded claims among them,
  hottest first (`ClaimSummariesByIDs`), and similar claims for the page chunks (`SimilarClaims`: one `%` per chunk
  through `idx_claims_title_trgm`, the best chunk per claim, threshold set transaction-locally in a read-only
  transaction). The matched rows carry their columns from the trigram scan; a join back to `claims` was planned as a
  hash join over a sequential scan of every claim, once per lookup miss (CI-D-017 (4); `testdata/explain_similar_claims.sql`:
  `docs/perf/entries/20261229-b-content-similar-claims-query.md`, route: `20261229-b-content-lookup-miss-route.md`).
  **Two passes** (NFR-PERF, the lookup miss at 100 000 claims): `similarTwoPass` runs `SimilarClaims` first at
  `similarFirstPass` (0.5) and only when that finds fewer than the limit again at the configured threshold; the answer
  is the same as one pass at the configured threshold, because it is ordered by similarity first. Inside each pass
  every chunk keeps its own first `lim` rows before the merge, which is also the same answer. Proved row for row
  against the old statement by `TestFR_PL_1_SimilarTwoPassSameAnswer` (enough at 0.5; not enough; ties at the cut;
  snippet basis; the same text twice). Measured: `testdata/explain_similar_two_pass.sql`,
  `docs/perf/entries/20261229-b-content-similar-two-pass.md` (strong matches 166 → 72 ms; the worst case, many weak
  matches only, 163 → 194 ms) and the route `20261229-b-content-lookup-miss-two-pass-route.md` (P99 457 → 169 ms).
- **Claim page** (`detail.go`, FR-CL-3): the caller's ban state is read first (`auth.AccountStatus`, a short pool read,
  never inside a transaction); then the part every viewer sees alike (claim, vote stats, comment, evidence and source
  counts, creator's nickname) comes from the claim-page cache (below), which on a miss reads it in one read-only
  REPEATABLE READ transaction, so it agrees with itself; then a logged-in caller's own votes (`Votes.Mine`, one short
  pool read, no transaction open). The two bars are independent counts (`like` / `dislike`; `credible` / `partly_credible` / `not_credible`, three
  levels since CI-O-003): changing one never moves the other. Any of the three credibility values opens the stats and
  the AI summary (`CanSeeSummary` checks that a credibility vote exists, not its value); `vote_count` counts every
  row, a `partly_credible` one too.
  `stats` only for a caller with a credibility vote (spec 8.1) or for the claim's creator, who may not cast one
  (CI-B-003 (1)) but sees the stats of their own claim (CI-B-004 (7); `createClaim` returns zero stats); guests get
  `stats` and `my_votes` null.
  `vote_count`, `comment_count` and `evidence_count` on the page are counted from the rows; the columns on `claims`
  are the copies the hot-list job (FR-CL-1) will rebuild for lists (CI-B-003 (5)). `ai_summary_available` is false
  until D's summary exists (M3); `bounty_ids` is not filled yet (CI-B-004).
- **allowed_actions** (`AllowedActions`): guest, banned user or folded claim → none; otherwise `vote` (not for AI
  accounts, architecture 10), `comment`, `add_evidence`, `create_bounty`. Other actions come with their features
  (CI-B-004).
- **Comments** (`comment.go`): the claim row is read `FOR SHARE` (`Directory.Claim`), so a concurrent fold waits for
  the comment's commit and a later comment sees the fold (E34). The comment row and its `comment.created` outbox row
  (ids only, never the body) are written in one transaction. The `claims` row is not updated (it would be a lock hot
  spot, and a `FOR SHARE` holder must not update the row). The list resolves a page of authors with one
  `UserDirectory.Nicknames` read on the same transaction.
- **Evidence** (`evidence.go`, FR-CL-5): `ParseEvidence` checks the body first (stance; body 1–1000 characters;
  `source_url` `^https?://` with a host, at most 2048 characters, never fetched (E32); at most 5 distinct, well-formed
  material keys; a link or a material is required (E31, E52)): a refused body stores nothing and never reaches the
  object store. The handler follows "Slow work before the transaction" of `platform/idempotency/README.md`
  (CI-B-032 (a)): `idempotency.Lookup` on the pool answers a missing key (400), a reused key (422) and a replay (the
  stored 201) without asking the object store, so a retry of a committed request still gets its 201 when the store is
  down. Then `MaterialVerifier` checks the material keys **outside any transaction**: no pool connection is held while
  the store answers, so a hanging store cannot starve other requests (`TestFR_CL_5_EvidenceStoreHangPool_Integration`).
  Then `idempotency.Run`; a refusal of the material check is answered from inside the run, so a retry that raced its
  own first request is still replayed (`TestFR_CL_5_EvidenceRetryRacesFirst_Integration`); numbers: `docs/perf/entries/20261231-b-content-evidence-cert-store-outside-tx.md`). In the run, the claim row
  is locked, then the evidence row, one `evidence_materials` row per material (type and size
  as the object store reports them, not as the client says) and the `evidence.submitted` outbox row (ids, stance and
  `source_type` only, never the body or link) are written in that transaction, with the claim row `FOR SHARE` as for
  comments (E34: author 409, others 404). A replay re-signs its download links (`ResignMaterials`, one pool read after
  the run), so a stored body never hands out an expired link. Evidence and comments are separate tables, lists and
  events. `tips_total` in `listEvidences` is Σ tip points per item from **Tips** (`api.go`, `Deps.Tips`): `cmd/api`
  adapts `ledger.TipTotals` (`claim_tips.go`), one query for all ids of the page on the list's transaction
  (CI-A-016 (3)); nil = `NoTips` (every total 0). `createEvidence` answers 0 (a new item has no tips).
- **MaterialVerifier** (`api.go`): `Verify(ctx, userID, keys)` → mime and size per key, or `ErrMaterialInvalid` /
  `ErrMaterialsUnavailable` (both 400 on `material_keys`; conventions §4 keeps 422 for key reuse); `DownloadURL(key)`
  for `MaterialRef.download_url`. Module bounty may use it through `cmd/api` (CI-A-004 (4)).
- **Object store** (`objstore.go`, `upload.go`, CI-B-006 (4)): `MinIOMaterials` is the production `MaterialVerifier`
  and `Uploader`, in bucket `<ns>-yt-materials`. Keys are `<purpose>/<user_id>/<ulid>`; the uploader is the key prefix
  only. `PresignRequest.purpose` (CI-B-030 (5)) is `evidence` (the default) or `certification`, another value 400 on
  `purpose`. The prefix decides who may use a key: `Verify` (createEvidence, bounty submissions through `cmd/api`)
  takes `evidence/` keys only, `VerifyCertification` (`CertificationVerifier`, createCertification in module account
  through `cmd/api`'s `accountCertMaterials`) takes the caller's `certification/` keys only, with the same checks;
  `DownloadURL` signs `evidence/` keys only (any other key is `ErrMaterialInvalid`), so a certification material is
  never readable through a link. This module holds the shared check; no module asks another which keys it used. `presignUpload` (`Active`, stores nothing) validates `PresignRequest` and signs a PUT valid 15 minutes with
  `Content-Type`, `Content-Length` and `If-None-Match: *` as signed headers, so MinIO itself refuses another type or
  size, and the link writes once (a second PUT is 412: the file cannot be swapped after `Verify`). `Verify` (3 s
  timeout for all keys) checks the prefix, then `StatObject` (1 byte to 10 MB, one of the four types) and the first
  512 bytes of that same version (`If-Match` on the stat's ETag) against the declared type (an HTML page labelled
  `image/png` is refused); a missing object is `ErrMaterialInvalid`, a store that does not answer is
  `ErrMaterialsUnavailable` (its cause is logged at warn; the client sees 400). At startup `cmd/api` checks that the
  bucket exists and logs an error if not (not fatal). Links are signed by a second client
  on `YT_MINIO_PUBLIC_URL` (`config.Config.MinIOPublicURL`, passed in by `cmd/api`; empty means `YT_MINIO_ENDPOINT`)
  with the region set (`YT_MINIO_REGION`, default `us-east-1`) and path-style lookup, so signing never sends a request
  and a link is `<public URL>/<bucket>/<key>`. Under compose the public URL is the edge (`https://localhost`), which
  passes `/yt-materials/` to MinIO with the browser's `Host`, the only header a download link signs (integration
  finding 1). The edge routes only the compose bucket (CI-A-015): in a namespace leave `YT_MINIO_PUBLIC_URL` empty;
  `cmd/api` logs a warning otherwise. Stat, read and the bucket check always use `YT_MINIO_ENDPOINT`. `cmd/api/materials.go` reads the variables
  (`platform/config` holds only the endpoint, CI-B-007); without endpoint and credentials it wires `NoMaterials` and
  no `Uploader`: materials are refused and `presignUpload` answers 503 (degrade, architecture 11.3).
- **Rate limit on `presignUpload`** (`ratelimit.go`, owner decision on CI-B-007 (4)): 30 links per user in any 60
  minutes (`PresignPerHour`; no `config_params` key yet). `Limiter` is a sliding window: one Redis Lua script on the
  ZSET `yt:<ns>:rl:presign:<user_id>` prunes, counts and records atomically, so parallel requests at the limit let
  exactly N through on every API instance. The TTL is exactly one window, without the ±10% jitter of conventions §10
  (a shorter TTL would drop requests that still count). Time is the app clock (fake in tests), not Redis `TIME`. Over the limit: 429 `RATE_LIMITED` with `Retry-After` (seconds
  until the oldest link leaves the window). Only a request that would get a link counts (not a 400 body or a 503 store).
  Redis absent or failing: an in-process window with half the limit (15, per instance; architecture 11.3, stricter on
  writes; each entry keeps its own window; the warning is logged at most once a minute; a request whose client has
  gone is refused and not counted). The slot is taken before signing. `Allow` reads the clock before the window's lock
  (or the Redis round trip), so parallel requests can arrive out of order: the in-process window treats a time before
  its last admission as that later time, and the script caps the wait at one window (`TestNfrSec_LimiterLateTimestamp*`;
  before, `Retry-After` could be 61 on a one-minute window). `cmd/api` also gives a `Limiter` to module account for the
  register/login limit per address (NFR-SEC). The in-process fallback keeps one map per action, each capped at
  `memWindowMax`, so many addresses on login cannot fill it and refuse presign (`TestNfrSec_LimiterFallbackPerAction`).
  The Redis call is bounded at 200 ms (`boundedRedis`, `limiterRedisTimeout`): `castVote` and `createComment` call
  `Allow` inside their idempotency transaction, and a slow Redis must not hold that connection; a slower answer falls
  back to the in-process window. The same `Limiter` (one instance in `cmd/api`) serves the `castVote` limit of module
  vote. The limiter is generic (`Allow(action, subject, limit, window)`); CI-B-007 proposes moving it to `platform/`
  so votes and page binding use the same one.
- **Page binding** (`bind.go`, FR-PL-5, architecture 9.6 step 5): body → config (`lookup.strip_params`,
  `lookup.bind_per_hour`, read before anything else) → claim check and "pair already bound?" on pool reads (404/409
  use no quota; an existing pair answers 200 at once, without quota, so a repeat is never a 429) → `Limiter`
  (`bind`, per user, 1 h; Redis down: half, 10 per instance) → one transaction: `claims` row `FOR SHARE` (a racing
  fold waits; checked again), `INSERT … ON CONFLICT ON CONSTRAINT uq_claim_sources DO NOTHING`, and only when a row
  was inserted the `claim.source_bound` outbox row. Repeats and races of the same pair (same user or not) all answer
  the same 200; the first confirmer stays `bound_by`. E28 limits new bindings; a confirm that passed the limiter keeps
  its unit even if the transaction then fails (rare: a fold in between, a 500). After every successful confirm, inserted or not, `lookup.ForgetURL` runs: a racing confirm waits on the
  unique index for the first commit and may answer before the first caller's delete, so each caller deletes for
  itself, and whoever got 200 sees the binding in their next lookup.
- **One object, one evidence item** (CI-B-006 (5), migration `0003`): `uq_evidence_materials_object_key`. A second
  use, also by two racing requests that both passed `Verify`, is 400 `material_used` on `material_keys`. The
  migration keeps duplicate rows that development databases already hold: the oldest row per key keeps it, the others
  get `#dup-<id>` (no valid key contains `#`), and the down file restores them.
- **Hot list** (`hot.go`, FR-CL-1, spec 13.2, architecture 6). `HotJob.Recompute` (run by `cmd/worker/hot_job.go`
  every `hot.recompute_seconds`, 60): one read-only REPEATABLE READ transaction reads the inputs (`vote.Reader.Activity`
  through the `HotVotes` adapter on the same `tx`, and `HotInputs` for visible comments and active evidence); Go
  computes `(new votes × hot.weight_vote + new comments × hot.weight_comment + new evidence × hot.weight_evidence) ×
  0.5^(hours since last participation ÷ hot.half_life_hours)`, rounded to 2 decimals. "New" = created within
  `hot.window_hours` (rows, not events, CI-B-003 (6); a changed credibility vote is participation but not a new vote).
  Last participation = the newest of the claim's creation, a vote write, a visible comment, an active evidence item,
  a page binding (owner, CI-B-009 (2); a binding moves the start of the decay but adds nothing to the base). Folded
  comments and evidence are not participation; claims scoring 0 are listed (CI-B-009 (3)).
  `TestFR_CL_1_ParticipationRules_Integration` has one case per rule.
  The same run rebuilds `vote_count` (both kinds), `comment_count`, `evidence_count` and `last_activity_at`
  (CI-B-003 (5), CI-B-004 (5)). Only rows whose values changed are written, 500 per `UPDATE` statement (each commits
  on its own, so no claims row stays locked for a whole run; `status`, `version`, `updated_at` are not touched). Then
  the ZSET `yt:hot:claims` (no TTL, conventions §10) is replaced in one `MULTI`/`EXEC` from the top `hot.top_n` normal
  claims of PostgreSQL, so a reader sees the old or the new list, never a mix. A second run at the same instant writes
  nothing. A Redis failure is logged, not an error: PostgreSQL is already updated and readers fall back. When the
  write fails the job also tries to delete the key (it has no TTL, and a Redis that still serves reads would
  otherwise serve an old list for ever).
  `Recompute(ctx, ids)` recomputes only those claims. The minute job always rebuilds the ZSET; a run over ids
  rebuilds it only when the set of the top `hot.top_n` may have changed (`listPatch`, 2027-01-02): if every touched
  claim is either listed, normal and its score did not go down (its score is raised in place with one `ZADD XX`), or
  unlisted and folded or strictly below the lowest member of a full list, the ZSET is already the list a rebuild
  would write, and the 100-row `HotClaims` read and the `MULTI`/`EXEC` are skipped (`run.Kept`). This relies on the
  ZSET being exact before the run: a per-process flag (`hotZSetExact`) is set by a successful rebuild and cleared by
  a failed one, so a new process or a failed write rebuilds first, and it is cleared before the first `UPDATE` of any run
  (a failed batch of the minute job leaves PostgreSQL ahead of the ZSET); a ZSET without exactly `hot.top_n` members
  (empty, short, or longer after `hot.top_n` was lowered) is rebuilt, and so is a list whose lowest member scores 0
  (a claim created since, at 0 and not consumed by this group, would enter on a rebuild). Limit: the flag cannot see
  changes made on the Redis side (a Redis restored from an older RDB/AOF, a failover to a lagging replica, a second
  worker or a hand-written key with exactly `hot.top_n` members); such a list stays until the minute job's rebuild,
  at most `hot.recompute_seconds`, where before every event rebuilt it. A generation mark next to the key would close
  this but needs a key name in `docs/conventions.md` §10 (owner). Measured in `docs/perf/entries/20270102-b-content-hot-event-run.md`. Every
  `Recompute` of a process holds one mutex (`hotRecomputeMu`, taken after the parameters are read and before any
  connection is taken): the minute job and the consumer below run in one worker, and two overlapping runs could
  otherwise commit an older snapshot's scores or `EXEC` an older top list after a newer run. Several worker processes
  are not covered by it (compose runs one; the minute job repairs a lost update within `hot.recompute_seconds`).
- **hot-score-updater** (`hot_updater.go`, `cmd/worker/hot_updater_job.go`, NFR-CONS part (b), PRD 9 一致性
  "热度最终一致 ≤ 5 秒", `events/topics.yaml`). The consumer group of `claim.events` for `vote.cast`,
  `comment.created`, `evidence.submitted`, `claim.folded`, `claim.restored`: `HotUpdater.Handle` calls
  `Recompute(ctx, [aggregate_id])`, so the hot list follows a vote within the relay's and the consumer's delay (tens of
  milliseconds in the test) instead of the minute. It copies nothing from the event; the recompute reads the rows,
  so order does not matter and a redelivered event finds every value equal and writes nothing (no `processed_events`,
  as es-indexer-claims). Other events of the topic are skipped; a malformed envelope or one without a claim aggregate
  is permanent (logged, committed); a database error is retried (offset not committed); a Redis failure is no error
  (PostgreSQL updated, readers fall back, E35). The minute job stays: it applies the time decay and repairs anything
  an event missed. An event whose `occurred_at` is older than `HotEventMaxAge` (2 min, two periods of the minute job
  at its 60 s bound; the job also runs once when the worker starts) is skipped without a recompute, because a
  minute-job run has read its row since: a new group starts at the first offset (`kafka.NewReader`), and without the
  skip its first deployment, or a catch-up after an outage, would recompute once per old event while live votes wait
  behind them. The minute job's full run holds `hotRecomputeMu` for the whole scan, so a consumer event waits for it;
  how long that is with many claims is measured in M6 (`make perf`; if it is over 1 s, coalesce events per claim or
  lock the ZSET rebuild apart from the scan). Cost: one `Recompute` per event (one short read transaction with
  `VoteActivity` and `HotInputs` for the one claim, at most one `UPDATE`, then a Redis pipeline of `ZCARD`, the
  lowest member and the claim's score; the top `hot.top_n` read and the `MULTI`/`EXEC` only when `listPatch` cannot
  rule out a change of the list). So `VoteActivity` and `HotInputs` still run once per participation write (the owner's
  load runs of 2027-01-02 counted about 68 480 of each for the writes of S2 and S3): that is what keeps the list
  within the 5 s of NFR-CONS. Coalescing the events of one claim (one recompute per claim per short tick) would
  need either a batch handler in `platform/kafka` or committing offsets before the recompute; the options are in
  `docs/contract-issues.md` CI-B-038.
- **getHotClaims**: reads only `hot.top_n` and `hot.page_size` (a bad job parameter cannot break the home page).
  `ZCARD` + `ZREVRANGE` in one pipeline, bounded to 200 ms by `boundedRedis` (the platform client ignores context
  deadlines on the socket, so the wait itself is bounded); then the rows by id (`ClaimSummariesByIDs`, `bpchar[]` so
  the primary key is used; normal only, so a claim folded since the last run disappears at once). Redis nil, failing,
  slow, or the key missing → `HotClaims` +
  `CountHotClaims` in one read-only snapshot (E35, index `idx_claims_hot`). Ties: PostgreSQL orders them by
  `created_at DESC, id DESC`; the ZSET by member descending, i.e. by id, the same order because claim ids are ULIDs
  minted at creation.
- **Claim-page cache** (`cache.go`, NFR-CACHE, architecture 6). Cache-aside, key `yt:claim:<id>` (JSON of the
  viewer-independent part), PostgreSQL is the truth:
  - *Expiry and avalanche*: TTL 60 s, an id that names no claim 30 s, each ±10% jitter, so entries written together
    do not expire together. The TTL bounds what no write deletes: `hot_score` and the counters the minute job writes
    (FR-CL-1), the creator's nickname.
  - *Penetration*: a malformed id is 404 before any read (conventions §1); an unknown id is cached as a `missing`
    marker, so repeating it does not reach PostgreSQL. No Bloom filter: ids are ULIDs, checked first.
  - *Breakdown*: concurrent misses of one entry in one process share one PostgreSQL read (`flight`, a small
    singleflight; the flight key includes the generation, so a request that starts after an invalidation never joins
    a read that started before it). The shared read runs in its own goroutine on a context no single caller can cancel,
    bounded to 2 s (`pageLoadTimeout`, like lookup's budget; a read that queues longer for a pool connection fails
    every caller that joined it, with 500); every caller, the first included, stops waiting when its own request ends.
    A panic in the read becomes an error for all callers.
  - *Invalidation*: every write that changes the page calls `PageCache.Forget` after its commit and before it answers:
    `castVote`, `removeLike` (module vote, through `cmd/api`'s `votePages`), `createComment`, `createEvidence`,
    `bindClaimSource`; a replay forgets too (heals an attempt that committed but died before its delete). Forget
    sets `yt:claim:gen:<id>` to a fresh ULID (TTL 1 h; not INCR, which restarts at 1 after the key expires: ABA) and deletes the entry in one `MULTI`; a reader reads entry and generation
    in one `MGET` and writes back with a Lua compare-and-set, so a page read before a commit is never stored after it.
    Folding (P1, moderation) must call it too. A failed delete is logged and left to the TTL (CI-B-010 (2)).
  - *Redis down or slow*: every call is bounded to 200 ms by `boundedRedis` (500 ms for Forget); the page is then read
    from PostgreSQL (E35), still through the single flight.
  - *Vote counts*: no separate `HINCRBY` counter (CI-B-010 (1)); the stats are part of the entry and every vote drops it.
  - *Old entries after a deploy*: an entry without `stats.dislike_count` (written before CI-O-002) or without
    `stats.partly_credible_count` (before CI-O-003) is treated as unreadable (`decodePage`) and rebuilt from
    PostgreSQL, so getClaim never serves stats without a field or with a guessed 0.
  - *Hit rate*: `Service.PageStats()` counts hits, misses and PostgreSQL loads per process; the same hits and misses
    go to Prometheus as `cache_requests_total{cache="claim_page"}` (below). 97% on the test mix (20 claims, long-tail
    reads, one write per 50 reads).
- **Cache counters** (`cache_requests_total{cache,result}`, `platform/metrics`, CI-O-010). Three fixed names, the
  constants `CacheName*` in `api.go`. A miss is every read PostgreSQL answers: not cached, unreadable, Redis down or not
  configured.

  | `cache` | Key | What one hit or miss is |
  |---|---|---|
  | `claim_page` | `yt:claim:<id>` | one read of the page per `getClaim` and per `getAiSummary` (`Service.page`); the same count as `PageStats` |
  | `claim_counts` | `yt:claim:cnt:<id>` | one per **distinct** claim of a list whose three counts are filled (`SummaryCounts.Fill`: hot list, search, newest list, my claims, both lookup steps); the `MGET` reads one entry per claim |
  | `hot_list` | `yt:hot:claims` (ZSET) | one per `getHotClaims` request (`hotFromRedis`); a miss is also an empty ZSET (not built yet), where PostgreSQL answers (E35) |

  Vote stats have no cache of their own (they are part of `claim_page`); modules vote, account and review read no
  cache, so they count nothing. `TestNfrCache_MetricsClaimPage_Integration`, `…ClaimCounts…`, `…HotList…`.
- **Clean-up of unused uploads** (`cleanup.go`, CI-O-012 (3), `docs/deferred.md` row 5). `UploadCleanup.RunOnce`, run
  by the worker at start and then every hour (`cmd/worker/upload_cleanup_job.go`, job `upload-cleanup`; idle without a
  configured object store; one run is bounded by 10 minutes). One run:
  1. takes the session advisory lock `pg_try_advisory_lock` (key "yt-clnup") on **one** pool connection; when another
     instance holds it, the run is skipped. The run opens no transaction and takes no other connection: the
     reference queries run on that same connection, so nothing in PostgreSQL waits on the object store. The lock is
     released at the end; if the unlock fails, the connection is closed instead of going back to the pool;
  2. lists `evidence/` and `certification/` (at most `CleanupScanPerPrefix` = 5 000 each; the next run of the same
     process resumes after the last listed key, and starts again from the first key after the end) and keeps the
     objects whose last modification is older than `UnusedUploadAge` = 24 h. The cursor lives in the process: a
     worker restarted more often than once per walk of a prefix starts at the first key each time, and objects
     beyond the first 5 000 keys of that prefix wait until it runs longer;
  3. asks every `Referencer` which old keys a record refers to: `ReferencedEvidenceMaterialKeys`
     (`evidence_materials.object_key`, any evidence status, by `uq_evidence_materials_object_key`),
     `account.ReferencedCertificationKeys` (`certifications.material_keys`, any status) and
     `bounty.ReferencedMaterialKeys` (submission materials, a1), in chunks of 1 000 keys. **If any of them fails, the
     run deletes nothing**;
  4. deletes the old keys no one named, at most `CleanupDeletePerPrefix` = 500 per prefix (when the cap stops it, the
     next run looks at the same window again). A refused delete is counted, the run goes on.

  Both limits and the age are constants. Metric of this module (`docs/conventions.md` §8):
  `yt_unused_uploads_deleted_total{prefix}`, `prefix` = `evidence` or `certification`, registered at the first run
  (the API server never exports it). The log has one line per run with counts (`listed`, `old`, `referenced`,
  `deleted`, `failed`), never a key. A module that starts storing upload keys must be added to `uploadRefs` in
  `cmd/worker`, or the job deletes its objects. Known limit: a request that uses an upload more than 24 h old and
  commits between the reference query and the delete refers to a deleted object (a window of milliseconds; the
  presigned link lives 15 minutes). No before-and-after numbers: the job runs hourly and changes no index
  (`docs/conventions.md` §15 (b)). Tests: `TestUploadCleanup_Integration` (referenced old stays, unreferenced old goes,
  young stays, counter, no key in the log), `…_ReferenceQueryFails_…`, `…_OneInstanceAtATime_…` (pool of 2),
  `…_CapAndCursor_…`, `…_MinIOListAndRemove_…` (real MinIO), `cmd/worker` `TestUploadCleanup_Wiring_Integration`.
- **Evidence snapshot for the AI summary** (`snapshot.go`, FR-PL-3 server side, CI-D-001, contract
  `api/internal.openapi.yaml` `getClaimEvidenceSnapshot`). `GET /internal/ai/evidence/{claim_id}?evidence_hash=`:
  read-only, one REPEATABLE READ transaction (`ClaimExists`, then `ListEvidenceSnapshot`: active evidence, `ORDER BY
  id COLLATE "C"`). `EvidenceHash` is `components.schemas.EvidenceHash`: SHA-256 over `<id> 0x1F <stance> 0x1F
  <hex SHA-256 of body> 0x0A` per item, id ascending (sorted again in Go, so the caller's order never matters); no
  items = SHA-256 of "". Equal to the parameter → 200 with the items the hash covers; different → 409
  `CONTENT_CHANGED`; unknown id → 404 (a folded claim is still served); a bad id or hash → 400. Errors use the
  internal body `{code, message}` (`WriteInternalError`), not the public error body. `SnapshotOn(ctx, q, id)` takes a
  transaction so the FR-PL-3 request path can compute the hash inside its own transaction. The route is registered
  by `RegisterInternal` on the group that `cmd/api/internal_api.go` puts behind `X-Internal-Token`
  (`AI_SERVICE_TOKEN`; SHA-256 digests compared with `subtle.ConstantTimeCompare`; an empty variable refuses
  everything). The module knows nothing about the token, so A's `getPrecheckInput` joins the same group.
- **`VerifyFacts(ctx, q, claimID)`** (`api.go`, CI-A-030 (2)): the claim's title and its current `evidence_hash`
  (the same `EvidenceHash` over the same `ListEvidenceSnapshot` rows, so the route above accepts it) for module
  bounty's `getVerifyInput`. Read-only, no lock, on the pool or the caller's transaction; any claim state is served;
  unknown id → `ErrNotFound`. Tests: `TestFR_BT_11_VerifyFacts*` (the pool-of-2 test included).
- **AI summary** (`summary.go`, FR-PL-3 server side, CI-D-001 (5), CI-B-013). Store: `ai_summary_tasks`
  (migration 0007, owned by this module), one row per task: `pending` → `done` (summary, model, `evidence_count`,
  `tokens_in`, `tokens_out`; `finished_at` is `generated_at`) or `failed` (`error_code`). The unique index
  `uq_ai_summary_tasks_live` allows one row that has not failed per (claim, hash). The SQL is plain pgx in
  `summary.go` (no `sqlc` binary in the sandbox; precedent CI-D-002 (4)); it can move into `queries/claim.sql` with
  the next `make gen`. Every write to one claim's rows first takes
  `pg_advisory_xact_lock(hashtext('ai_summary_tasks'), hashtext(claim_id))`, so the request, result and failure
  of one claim never interleave.
  - *Read* (`Service.AiSummary`): page cache for visibility and creator, `Votes.Mine` on the pool, the current
    snapshot hash (its own read transaction), then one indexed query for the row of (claim, current hash) that has
    not failed, else the latest failed one. `done` → 200. `pending` younger than `SummaryTaskTimeout` (5 min) → 503
    `AI_UNAVAILABLE` + `Retry-After: 10` (CI-B-013 (2): one model call takes at most 8 s, `YT_AI_CALL_TIMEOUT_S`,
    plus about a second for the two outbox hops). `failed` and still inside its wait → 503 with `Retry-After` = the
    seconds left (up to 300 or 3600): not capped on purpose, because nothing changes before then; a client whose
    retry budget is shorter shows 「AI 暂不可用」 at once instead of retrying in vain. Otherwise the read requests a summary (CI-B-013 (3)) and answers 503 + `Retry-After: 10`. New or
    folded evidence changes the hash, so an old summary stops being served at once; if the evidence returns to a
    hash that has a summary, that summary is served again.
  - *Request* (`requestSummary`, one transaction): take the lock and decide again on the transaction (a failure or
    result that committed since the read is seen, so a failure's wait is never skipped); close a `pending` row of this hash older than 5 min as
    `failed`/`TIMED_OUT`; insert a new `pending` row (`ON CONFLICT ... DO NOTHING`); only if it was inserted, write
    `ai.summary_requested` (topic `ai.tasks`, aggregate `claim`, key `claim_id`, payload `task_id`, `claim_id`,
    `evidence_hash`). Row and message commit together; of many concurrent readers exactly one inserts.
  - *Wait after a failure* (`failureWait`): `MODEL_UNAVAILABLE`, `BUDGET_EXHAUSTED`, `INPUT_UNAVAILABLE` (sent by
    ai-service with `retryable=true`, CI-D-001 (3)) → 5 min; any other code, also an unknown or empty one → 1 hour.
    The server's own codes `TIMED_OUT`, `STALE`, `SUPERSEDED` → no wait. `retryable` is not stored: the only code
    sent both ways, `INPUT_UNAVAILABLE`, is `retryable=false` only when the content changed, and then the hash is no
    longer current anyway.
  - *Results* (`SummaryResults`, used by `cmd/worker/ai_result_summary.go`, the summary part of the one
    `ai-result-handler` job in `ai_result_job.go`, CI-B-013 (4)). Both run on the worker's transaction that also
    inserts the `processed_events` row of the `event_id`, so the mark and the effect commit together and a
    redelivery writes nothing. `Completed` stores the summary only when the task was sent for this claim, has no
    terminal result yet (`pending`, or `failed`/`TIMED_OUT`), and the echoed hash equals the task's and the claim's
    current hash; otherwise `unknown`, `duplicate` or `stale` (the row ends as `failed`/`STALE`). A *late* result of
    a `TIMED_OUT` task is still stored while its hash is current and no summary of it exists (a backlog longer than
    5 min must not drop every result); the newer `pending` task of that hash then ends as `SUPERSEDED`. An empty or
    blank `summary` (the schema has no `minLength`, CI-B-014) is never served: the task ends as `INVALID_OUTPUT`. `Failed`
    ends a task with no terminal result yet with ai-service's `error_code`. One terminal result per `task_id`
    (CI-D-001 (5)). A database error is retried by the consumer (offset not committed); a payload that fails its
    schema is Permanent (logged, committed). Results the job has no route for yet (verify, screen) are logged at
    WARN and committed, with no `processed_events` row.
  - *References* (CI-C-008 (9), migration 0010 `ai_summary_tasks.refs`). `ai.summary_completed.references` is
    optional and not trusted. `Completed` checks it with `CheckReferences` against the active evidence of the claim
    read on its own transaction (the snapshot whose hash is the task's): kept are entries whose `evidence_id` is an
    active item of this claim and whose marker `[n]` is in the text. Dropped: another claim's or a folded or unknown
    id, an `n` that two entries give to different items (ambiguous, decided before the active filter, so the marker is never linked to the
    other item), an entry without a marker. Every marker `[digits]`
    without a kept entry is removed from the stored text (also `[01]`, not the plain number), so every marker served
    has exactly one entry. Numbers are not renumbered (a gap stays; a3 already renumbers before sending). Text that is
    blank after this ends the task as `INVALID_OUTPUT`, as an empty summary does. A payload whose `references` fails
    the schema (null, more than 20, `n` outside 1–20, extra key, bad id) is Permanent. `getAiSummary` returns
    `references` ordered by `n`, omitted when empty; a summary stored before this change has `refs = '[]'` and is
    served as before.
  - *No Redis*: nothing of the summary is in Redis. A Redis read cache in front of the table was allowed (owner,
    CI-B-013) but not built: a read already computes the snapshot hash in PostgreSQL, and the extra indexed query is
    cheap. If one is added, the rule is: key by (claim, hash), cache only `done` rows (they never change), never
    cache `pending` or `failed`, so nothing needs invalidating. Known costs: a reader that computed an older hash
    just before new evidence can send one extra task (its result is `stale`, never served); every read hashes all
    active evidence bodies (fine for today's claim sizes; an evidence version counter would avoid it).
    Follow-up: no retention yet. `failed` rows and rows of old hashes stay; a later cleanup job may delete them
    after some days (keep `done` rows, which an evidence change can make current again).
- **The three counts of `ClaimSummary`** (`counts.go`, CI-C-010 (2)(3)), on every operation that returns one
  (`getHotClaims`, `searchClaims`, `lookupClaims` through `LookupReader`, `getClaim`, `createClaim`):
  `sources_count` (bound pages, the number `ClaimDetail.sources_count` shows), `recent_participants` (distinct users
  who cast or changed a vote, posted a visible comment or submitted active evidence at or after now − 24 h, a rolling
  window; folded comments and evidence do not count, CI-B-009) and `recent_evidence` (active evidence of the same
  window). A page costs a fixed number of queries whatever its size: `SourceCounts`, `RecentEvidenceCounts`,
  `RecentClaimParticipants` (comments ∪ evidence) and module vote's `RecentVoters` (through `Votes`), merged per claim
  in Go, on one read-only snapshot opened after the list's own read has ended (AGENTS.md §8). Cache: one Redis entry per
  claim, `yt:claim:cnt:<id>`, TTL 60 s ± 10%, read with one `MGET` together with the page generation and written back
  with the same compare-and-set as the claim page, so `PageCache.Forget` (every vote, comment, evidence and binding)
  drops it and a write is visible on the next read. **How stale a number can be**: what no write drops is the window
  moving on (an item turning 24 hours old), so a count can lag the clock by up to the TTL, 66 s at most; Redis down or
  slow (200 ms bound) → PostgreSQL every time. `getClaim` reads the counts inside its page load (same snapshot, same
  60 s entry; an entry cached before this change lacks them and is rebuilt). The numbers do not depend on the viewer:
  a guest, a logged-in user and the author of a folded claim see the same. On the ES path a claim whose `verdict_state` changed since it was indexed is dropped from a filtered page while `total` stays ES's count, so for up to the indexing delay `total` can exceed the items (and `has_more` can point at an empty page).
- **Cross-module**: `api.go` declares `UserDirectory` (`cmd/api` passes `account.Directory{}`) and `Votes` (`cmd/api`
  passes `claimVotes`, an adapter over `vote.Reader`); `hot.go` declares `HotVotes` (`cmd/worker` passes `hotVotes`,
  an adapter over `vote.Reader.Activity`). This module never reads `users` or `votes` itself.

## Tests

`make test-fr FR=FR-CL-1`: `TestFR_CL_1_*` (unit: the formula with decay, rounding and clock skew, parameters not
constants, `MaxPage`, `page` parsing; integration: formula, counters and `last_activity_at` from the rows, folded
comments and evidence ignored, a changed vote not new, the window edge included, a second run writes nothing, decay to
0 after the window; the ZSET (top 100, no TTL, scores) and `getHotClaims` for guests (order with a tie, page size,
counters, `total`, `has_more`, page 6 empty, bad pages 400, a claim folded after the run hidden and dropped by the
next run); E35 with a dead Redis, without Redis, with the key deleted and with a Redis that accepts but never answers
(answer within 1 s; unit test of `boundedRedis`), the job still updating PostgreSQL; the
every-claim scope (read only); pool of 2 with 6 runs and 6 reads). `cmd/worker`:
`TestFR_CL_1_WorkerVoteAdapter_Integration`. The hot tests recompute only their own claims and reset their scores
afterwards, because other packages set `hot_score` by hand in the shared database and run in parallel.

CI-C-010: `TestFR_CL_1_VerdictStates`, `TestFR_CL_2_ParseSearchVerdictFilter`, `TestNfrEs_QueryBodyVerdictFilter`,
`TestFR_CL_3_CountsOldCacheEntry`, `TestFR_CL_1_CountsApply` (unit); `TestFR_CL_1_VerdictFilter_Integration` (each
filter on the PostgreSQL and the Redis path, 21 provisional claims over two pages, `total` of the filtered list, a
folded claim left out, bad values 400), `TestFR_CL_2_VerdictFilter_Integration` (keyword and newest),
`TestNfrEs_VerdictFilter_Integration` (ES and pg_trgm answer the same; a state changed after indexing is hidden),
`TestFR_CL_1_SummaryCounts_Integration` (activity one second inside and outside the 24 h with a fake clock, folded
rows, one user active three ways counted once, a changed vote; the same numbers on the hot list and the filtered hot list (PostgreSQL and Redis paths),
search, getClaim for a guest, a user and the author of a folded claim, and both lookup steps; a cached entry served
until `Forget`), `TestFR_CL_1_SummaryCountsQueryPerCount_Integration` (6 claims = 4 queries = 1 claim; a second read
from Redis costs 0; after `Forget` only that claim is counted again), `TestFR_CL_2_CreateClaimCounts_Integration`, `TestFR_CL_1_SummaryCountsCacheEdges_Integration` (Redis down → PostgreSQL;
a `Forget` during a load: nothing stored), `TestFR_CL_1_SummaryCountsPoolOfTwo_Integration` (12 concurrent hot and search
reads on 2 connections), `TestFR_CL_2_VerdictFilterHandler_Integration` (filter with `domain`; ES down → pg_trgm filtered);
`cmd/api`: `TestFR_PL_1_SummaryCounts_Integration` (lookup on the production wiring).

`make test-fr FR=FR-CL-2`: `TestFR_CL_2_*` (unit: parsing, paging, fallback, LIKE escaping; integration: create, create
with source, invalid input, idempotent replay and 12-way race, pool of 2 with 12 creates, E30, keyword search, newest
first, E36 fallback on PostgreSQL). Search tests use random markers and rare two-character keys because the
integration database is shared and keeps rows between runs.

`make test-fr FR=FR-CL-3`: `TestFR_CL_3_*` (unit: comment parsing, allowed actions, folded visibility, paging;
integration: guest view, two independent bars, visibility and 404s, actions by viewer (banned, AI), create comment and
its outbox row, refusals (E14, bad token, banned, no key, bad id, unknown claim, invalid bodies), E34 on a folded claim
and a fold racing a comment, idempotent replay and 12-way race, pool of 2 with 36 concurrent requests, list paging and
folded comments). `cmd/api`: `TestFR_CL_3_ClaimPageProductionWiring_Integration` (castVote → getClaim on the real
wiring), `TestFR_CL_3_ClaimPagePoolOfTwo_Integration` (pool of 2 with the pool-backed ban reads of production) and `createComment` in `TestCI_B_001_BannedWritesRefused_Integration`.

`make test-fr FR=FR-CL-5`: `TestFR_CL_5_*` (unit: evidence parsing, E31 link rules, E52 material rules, field
errors, `NoMaterials` and the 400 mapping, `source_type`; integration: create with a link and with materials, materials
refused (foreign key, store unavailable), E31, E52, E32 link never fetched, E34 on a folded claim and a fold racing
the evidence, idempotent replay and 12-way race, list paging and folded evidence, pool of 2 with 24 concurrent
requests, one object used once and 10 requests racing for one object, migration 0003 on duplicate keys in a scratch
schema). Unit tests of the store need no MinIO: key format and owner, configuration and endpoints, local signing
(signed headers, 15 minutes, public host), an unreachable store, content sniffing, `ParsePresign`. Against the real
MinIO (`YT_TEST_MINIO_ENDPOINT`; they skip without it, as in CI): upload and verify for the four types with the
download returning the same bytes, the signed type, size and `If-None-Match` enforced by MinIO (a second PUT on the
same link is 412 and the first file stays), refusals (disguised HTML, SVG, empty,
10 MB + 1 byte, another user's object, missing), and the end-to-end flow through the HTTP API. These tests delete the objects they store. `cmd/api`:
`TestFR_CL_5_EvidenceProductionWiring_Integration` (no store: materials refused, presign 503),
`TestFR_CL_5_MaterialsProductionWiring_Integration` (MinIO from the variables) and `createEvidence`,
`presignUpload` in `TestCI_B_001_BannedWritesRefused_Integration`. Purposes (CI-B-030 (5)): `TestFR_AC_2_PresignPurpose`,
`TestFR_AC_2_CertificationKeys` (no MinIO: prefixes, each check refuses the other purpose, no download link for a
certification key) and `TestFR_AC_2_MinIOCertificationMaterial_Integration` (real MinIO).

`make test-fr FR=FR-PL-3` (server half; FR-PL-3 itself is agent D's): `TestFR_PL_3_*` (unit: `EvidenceHash` fixed
vectors, one computed outside Go, the empty set, insertion order, `source_url` left out, body, stance and removal
change the hash, separators; 400 cases checked against `InternalError` of `api/internal.openapi.yaml`; integration:
empty claim, folded evidence left out, id order, 409 on a stale hash after a body, stance or fold change, links and
materials not hashed, 404 unknown id, folded claim served, responses validated against the YAML, pool of 2 with 12
reads). `cmd/api`: `TestFR_PL_3_InternalToken*` (no, empty, wrong, prefix, longer, `Bearer` token → 401; unset
variable refuses everything; the token never logged) and `TestFR_PL_3_InternalRouteMounted`. The AI summary:
unit `TestFR_PL_3_E58_WhoMaySee`, `TestFR_PL_3_SummaryCompletedSchema` (also `ValidateFailure`, tokens within
`integer`), `TestFR_PL_3_E57_FailureWait`, `TestFR_PL_3_E57_RetryAfterSeconds`; integration
`TestFR_PL_3_E58_VoteRequired` (guest 401, stranger and liker 403 with nothing asked for, `ai_summary_available` per
caller, creator allowed), `FoldedClaim`, `E57_RequestOnce` (one task with the current hash, its `pending` row, outbox
topic, key and payload; no second task before the timeout), `ConcurrentReaders_OneTask` (pool of 2, 12 readers, one
task; after a timeout again exactly one `TIMED_OUT` and one new task), `CompletedServed` (`AiSummary` schema, folded
evidence not counted, tokens stored, a redelivery and a later failure ignored), `StaleResults` (new evidence before the
result, an unknown task, a task of another claim, a mismatched echo → `STALE` and asked again),
`NewEvidenceHidesSummary` (votes keep the hash, folding evidence changes it, unfolding serves the old summary again),
`LateResult` (late result of a timed-out task stored and the newer task `SUPERSEDED`; not when the newer one answered
first, not after ai-service's failure, not for an old hash; empty `error_code` accepted), `ConcurrentResults` (late and
newer result at once on a pool of 2, 5 rounds: exactly one stored), `TaskFailed` (retryable and not: `Retry-After` =
seconds left, no new request during the wait, one after it, new evidence asks at once), `E57_NoRedisNeeded` (no Redis
and a dead Redis: requested, stored and served), `ReaderAndLateResult` (12 readers and a late result at once on a
pool of 2, 5 rounds: no 500, one live row, served), `FailureSeenAfterLock` (a failure committed before the lock keeps
its wait), `EmptySummary` (empty and blank → `INVALID_OUTPUT`, 503), `References` (CI-C-008 (9): all valid; another
claim's id; a folded item; a marker without an entry; no `references`; a summary stored before 0010; markers only →
`INVALID_OUTPUT`), unit `TestFR_PL_3_CheckReferences`, `ReferencesSchema`, `ReferencesServed`. `cmd/worker`:
`TestFR_PL_3_ResultReferencesDecoded`, `TestFR_PL_3_ResultHandlerReferences_Integration` (event JSON with references
through the real job, stored and served), and: `TestFR_PL_3_Result*` (routing, other tasks skipped and
not marked, malformed messages Permanent before any transaction including missing required keys, database errors
retried and not marked, no summary text in logs, dedupe by `event_id`, empty `error_code`),
`TestFR_PL_3_ResultHandlerHandledTwice_Integration` (handler called twice directly, no Kafka: one `processed_events`
row per `event_id`, stored once, a later failure changes nothing), `TestFR_PL_3_ResultHandlerConcurrent_Integration`
(12 deliveries at once on a pool of 2: three event_ids of one task, one mark each, one terminal result) and `TestFR_PL_3_ResultHandlerRollsBack_Integration`
(a failed apply leaves no `processed_events` row; the retry applies).

`make test-fr FR=FR-PL-5`: `TestFR_PL_5_*` (unit: `ParseBind` accepted and refused bodies, the folded rule;
integration: bind with row, event and schema, E27 repeat by the same and another user and E27 20-way race (one row,
one event), E28 21st new confirm refused with `Retry-After` while repeats stay 200 and free, and the window moving on,
E28 50 parallel confirms → exactly 20, E28 refused requests not counted, E28 Redis down → in-process limit 10, E34
folded claim, a fold after the pre-check, and a fold blocked by an open bind until it commits, E14 guest
(`LOGIN_REQUIRED`) and banned, pool of 2 with 12 confirms, cache invalidation also on a repeat). `cmd/api`:
`TestFR_PL_5_BindThenLookup_Integration` (a cached miss turns into an exact match right after the confirm),
`TestFR_PL_5_E27_RaceThenLookup_Integration` (8 users racing; each one's next lookup is exact) and `bindClaimSource`
in `TestCI_B_001_BannedWritesRefused_Integration`.

`go test -run TestNfrCache ./internal/claim/ ./internal/lookup/` (add `-tags integration` for the PostgreSQL and Redis
ones): unit: `boundedRedis` never reports a finished call as slow (20 000 runs; the race fixed in this PR) and returns
the caller's own context error, the single flight (50 callers one call, keys independent, a waiter and the leader
leaving on their context, a panic releasing everyone), jitter within ±10%, Forget bounded on a hanging Redis, lookup
on a hanging Redis answering within its 300 ms budget;
integration: a guest hit with no PostgreSQL read and a TTL of 60 s ±10%, the viewer's own part not cached, 50 parallel
misses → 1 load, an unknown id loaded once (marker 30 s ±10%), TTLs spread, the generation a fresh ULID that never
repeats after the key expires (ABA), a stale write-back refused after a
concurrent Forget, a folded page from the cache only for its author, E35 with Redis refusing and with Redis hanging,
the 90% hit rate, comment/evidence/binding invalidating a cached page, pool of 2 with 12 readers and 12 commenters,
one hit and one miss of each cache counter (`claim_page`, `claim_counts`, `hot_list`; `lookup_bindings` in lookup).
`cmd/api`: `TestNfrCache_VoteInvalidatesCachedPage_Integration` (castVote, its replay and removeLike on a cached page,
production wiring).

`go test -run TestNfrCons ./internal/claim/ ./cmd/worker/ ./cmd/api/` (add `-tags integration` for the last; NFR-CONS
part (b)): unit: the handler recomputes exactly the claim of each consumed event, skips the other events, makes
malformed records permanent and database errors transient; the consumed events equal `events/topics.yaml`.
`cmd/api` `TestNfrCons_HotAndStatsWithin5sAfterVotes_Integration` (needs PostgreSQL, Redis and Kafka; skips
without them): production API wiring, the real outbox relay and Kafka, and the handler (not the worker's group
reader: it reads every partition of `claim.events` from the current end, so the topic is not replayed); 14 users at once cast likes, dislikes and the three credibility values with changes and removals on
two claims whose order the votes reverse; from the last vote's answer it polls until `getClaim`'s stats (cached page
filled before the votes), `claims.hot_score`, `claims.vote_count`, the ZSET score and `getHotClaims` (order, items)
all equal values this test counts from the rows with its own SQL, and fails after 5 s; then it handles every
received event again and nothing changes. The scores are compared exactly under one fake clock, so no real worker may
run in the test namespace (`YT_NS`) meanwhile: its jobs would rewrite the two claims with the real clock's decay.
`TestNfrCons_HotUpdaterSkipsEventsTheMinuteJobCovered` (unit): events older than `MaxAge` are skipped.

`go test -run TestNfrEs ./internal/claim/ ./cmd/worker/` (add `-tags integration`; `make test-fr FR=NFR-ES` looks
for `TestNFR_ES_`, not the `TestNfrEs` pattern of `docs/features.json`, CI-B-015):
unit (no ES): the breaker (one call to a failed ES per cooldown, ES again after it), not-applicable queries (empty, one
character), a cancelled request and a database error not tripping it, which ES errors are permanent, the query body (paging, `status` and domain filters, `2<75%`, no `_source`), a stale bulk
item not an error but another item error is, an ES answering 503 or not listening → PostgreSQL, a hanging ES cut off
by the timeout; `cmd/worker`: events not consumed are skipped without reads, malformed envelopes permanent, the
consumed events equal to `events/topics.yaml`. Against the real ES with IK (`YT_TEST_ES_URL`; they skip without it, as
in CI; each test uses its own alias and deletes its indices): IK cuts `新冠疫苗会导致不孕不育` into words, Chinese words in
another order find the claim, counters from PostgreSQL, a claim folded in PostgreSQL but not yet re-indexed left out,
the domain filter, the comparison with pg_trgm (logged), external versions (older and equal refused, the document
stays at the newest), `require_alias`, rebuild twice (alias moved, old index deleted, every claim loaded and
searchable), the catch-up pass (a claim created between load and swap, and an existing claim folded to version 2 and
written to the old index meanwhile: version 2 in the new index), a rebuild racing the indexer's `EnsureAlias` on an
empty cluster (alias on the new index only, writable), leftovers of a failed rebuild deleted, `GET /claims` through the handler on ES and
with a dead ES address, 12 searches on a pool of 2. `cmd/worker`: `TestNfrEs_IndexerFollowsClaimVersion_Integration`
(alias created on first use, a fold followed, a redelivered older event and `evidence.submitted` leave version 2,
unknown claim permanent), `TestNfrEs_IndexerESDownIsTransient_Integration`.

`go test -run TestNfrSec_PresignRateLimit ./internal/claim/` (CI-B-007 (4)): unit (no Redis): the sliding window at
the in-process limit, `Retry-After`, a failing Redis falling back to 15 with 429, bad bodies and 503 not counted, 50
parallel requests → exactly 15, two actions with different windows sharing the in-process map, a cancelled request not
counted, the outage warning throttled. With `-tags integration` and the real Redis: 50 parallel requests → exactly 30, the rest
429 with `Retry-After: 3600`, another user unaffected, room again after an hour; two limiters (two instances) share one
count and the key has a TTL of one window.

`make test-fr FR=FR-CL-7`: `TestFR_CL_7_*`. Unit: `ParseFavourite` (types, ids, bad JSON). Integration: save, list,
`my_favourite_id` (null for a guest and for another user), remove, a second remove 404, an empty list `[]`; a second
save with another key → the first row, replay, key reuse 422, key missing 400; 12 concurrent saves on a pool of 2 →
one row, every answer 201 with its id; unknown, folded-by-others and bounty targets; only one's own rows; paging newest
first; guest 401, banned 403. `cmd/api`: `TestFR_CL_7_BountyFavouriteProductionWiring_Integration` (the real
`bounty.TakerOf` adapter, the contract body, 12 users on a pool of 2). Exported for a1: `FavouriteID` (`api.go`) for
`BountyDetail.my_favourite_id`.

`make test-fr FR=FR-AC-7` (this module's half): `TestFR_AC_7_MyClaims*` — own claims only, the folded one included,
newest first, paging, an empty page; guest 401, banned 200, bad `page_size` 400.

# internal/claim — claims, claim page, comments, keyword search (agent B)

Contracts: PRD 3.2 / 8.1 / 13.2 (FR-CL-2, FR-CL-3, E30, E34, E36), `docs/conventions.md` §5 (paging), §6 (idempotency),
§7 (guests, bans), `api/openapi.yaml` tag `claims`, `events/schemas/domain-events.v1.json` (`claim.created`,
`claim.source_bound`, `comment.created`).
Tables owned here: `claims`, `claim_sources`, `comments`. Queries: `queries/claim.sql` → `claimdb` (sqlc).

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `searchClaims` | `GET /api/v1/claims` | guests allowed. `q` trimmed, ≤ 100 characters; empty → newest. `domain`, `page`, `page_size` (≤ 50), depth `page × page_size` ≤ 10 000. Folded claims never appear |
| `createClaim` | `POST /api/v1/claims` | `gates.Active()` (banned → 403 `ACCOUNT_BANNED`), `Idempotency-Key`. Title trimmed, 5–120 characters, no control characters; `domain` from the 9 codes; `source_url` optional (normalised with `lookup.NormalizeURL`); `via` optional, default `web` (CI-B-001). 201 `ClaimDetail` |
| `getClaim` | `GET /api/v1/claims/{claim_id}` | `gates.Optional()`: guests allowed, a token that is sent but bad → 401. Malformed or unknown id → 404. A folded claim is shown to its author only (PRD 13 "仅作者和后台"); others get 404. 200 `ClaimDetail` |
| `listComments` | `GET /api/v1/claims/{claim_id}/comments` | `gates.Optional()`. Visible comments, newest first (`created_at DESC, id DESC`); `page`, `page_size` (≤ 50), depth ≤ 10 000; folded comments hidden; same 404 rules as `getClaim` |
| `createComment` | `POST /api/v1/claims/{claim_id}/comments` | `gates.Active()`, `Idempotency-Key`. Body trimmed, 1–500 characters, `\r\n` → `\n`, line break and tab allowed, other control characters and bidi overrides/isolates refused, a body of only white space or invisible format characters (U+200B…) counts as empty. Malformed or unknown claim 404 (conventions §1); folded claim: 409 `CLAIM_FOLDED` (E34) for its author, 404 for anyone else (same as `getClaim`). AI accounts may comment. 201 `Comment` |

## How it works

- **Search** (`search.go`): `Searcher` interface. `PGSearcher` (the M2 path) matches a title that **contains** the
  keyword (`ILIKE`, with `%`, `_` and `\` escaped) **or** is trigram-similar to it (`title % q`, index
  `idx_claims_title_trgm`). Order: containing titles first, then `similarity`, then `hot_score`, then newest. The
  threshold is `config_params lookup.similarity_threshold`, set with `set_config(..., true)` inside one read-only
  transaction, so it never leaks to another request on the same pooled connection. Why both tests: Chinese has no word
  boundaries, so a two-character keyword shares no trigram with a title that contains it.
- **E36**: `FallbackSearcher{Primary, Fallback}`. `Primary` is Elasticsearch from P1 (nil in M2); when it is absent or
  fails, `PGSearcher` answers and a warning is logged.
- **E30**: not refused on the server. The client searches the draft title before submitting; similar claims rank first.
- **Create** (`service.go`): validation runs inside the idempotency run (a replay returns the stored 201). In one
  transaction: `claims` row, `claim.created` outbox row, then (with `source_url`) `claim_sources` row
  (`ON CONFLICT DO NOTHING`, `bound_by` = creator) and `claim.source_bound` outbox row, then the creator's nickname
  through `UserDirectory` on the same transaction. `config_params` are read before the transaction (AGENTS.md §8).
- **Claim page** (`detail.go`, FR-CL-3): the caller's ban state is read first (`auth.AccountStatus`, a short pool read,
  never inside a transaction); then one read-only REPEATABLE READ transaction reads the claim, the vote stats and the
  caller's votes (`Votes`), the comment, evidence and source counts and the creator's nickname, so the page agrees with
  itself. The two bars are independent counts (`like`; `credible` / `not_credible`): changing one never moves the other.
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
  object store. The handler calls `idempotency.Run` itself (not `Handle`): a missing key (400), a reused key (422) and
  a replay (the stored 201) are answered without asking the object store, so a retry of a committed request still
  gets its 201 when the store is down. Inside the run, material keys are verified by `MaterialVerifier` first, before
  the claim row is locked (only this request's own key row is held; the cost is one pool connection during the call,
  bounded by the verifier's timeout). Then the evidence row, one `evidence_materials` row per material (type and size
  as the object store reports them, not as the client says) and the `evidence.submitted` outbox row (ids, stance and
  `source_type` only, never the body or link) are written in that transaction, with the claim row `FOR SHARE` as for
  comments (E34: author 409, others 404). A replay re-signs its download links (`ResignMaterials`, one pool read after
  the run), so a stored body never hands out an expired link. Evidence and comments are separate tables, lists and
  events. `tips_total` is 0 until A provides a tips reader (tipEvidence, M5, CI-B-006).
- **MaterialVerifier** (`api.go`): `Verify(ctx, userID, keys)` → mime and size per key, or `ErrMaterialInvalid` /
  `ErrMaterialsUnavailable` (both 400 on `material_keys`; conventions §4 keeps 422 for key reuse); `DownloadURL(key)`
  for `MaterialRef.download_url`. Production uses `NoMaterials` (refuses every material) until `presignUpload` and the
  MinIO verifier ship as the next PR (owner decision 2026-12-22, CI-B-006); module bounty may use it through
  `cmd/api` (CI-A-004 (4)).
- **Cross-module**: `api.go` declares `UserDirectory` (`cmd/api` passes `account.Directory{}`) and `Votes` (`cmd/api`
  passes `claimVotes`, an adapter over `vote.Reader`). This module never reads `users` or `votes` itself.

## Tests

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
requests). `cmd/api`: `TestFR_CL_5_EvidenceProductionWiring_Integration` (`NoMaterials` on the real wiring) and
`createEvidence` in `TestCI_B_001_BannedWritesRefused_Integration`. FR-CL-5 `passes` stays false until material
evidence works against real MinIO (owner, 2026-12-22).

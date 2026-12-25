# internal/vote — likes and credibility votes (agent B)

Contracts: PRD 3.2 / 8 (FR-CL-4, E33, E34), `docs/conventions.md` §6 (idempotency), §7 (bans),
`api/openapi.yaml` operations `castVote`, `removeLike` (schemas `VoteRequest`, `MyVotes`, `ClaimStats`),
`events/schemas/domain-events.v1.json` (`vote.cast`). Table owned here: `votes`. Queries: `queries/vote.sql` → `votedb`.
Open questions: `docs/contract-issues.md` CI-B-003. Dislike: CI-O-002 (migration 0008).

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `castVote` | `POST /api/v1/claims/{claim_id}/votes` | `gates.Active()`, `Idempotency-Key`. Body `{kind, value}`: `like` → `like` or `dislike` (each replaces the other, CI-O-002), `credibility` → `credible`, `partly_credible` or `not_credible` (each replaces the others, CI-O-003). AI account → 403 `FORBIDDEN` "AI 账号不能投票"; the claim's creator casting a credibility vote → 403 `FORBIDDEN` "不能给自己发起的说法投可信度票" (a like or a dislike is allowed, CI-B-003 (1), CI-O-002); bad id or body → 400; unknown claim → 404; folded → 409 `CLAIM_FOLDED` "该说法已折叠" (E34); more than `ratelimit.vote_per_user_per_minute` (30) executed votes of one user in any 60 s → 429 `RATE_LIMITED` + `Retry-After` (NFR-SEC). 200 `MyVotes` |
| `removeLike` | `DELETE /api/v1/claims/{claim_id}/votes/like` | `gates.Active()`, no key (deleting twice gives the same state). Removes the row of kind like, a like or a dislike (CI-O-002). Unknown or malformed id → 404. Allowed on a folded claim (CI-B-003). 200 `MyVotes` |

## How it works

- **One vote per kind (E33).** `INSERT … ON CONFLICT ON CONSTRAINT uq_votes DO UPDATE … WHERE value <> new value`:
  PostgreSQL's unique key decides, so concurrent duplicates leave one row. A different value replaces the old one;
  the same value changes nothing and writes no event. Redis takes part only through `platform/idempotency` (the SETNX
  in-flight mark on the same key); when Redis is down the flow runs on PostgreSQL alone.
- **Folded claims (E34).** The claim is read through `Claims` (declared in `api.go`, implemented by `claim.Directory`
  and adapted in `cmd/api/vote_claims.go`) on the vote's transaction, `FOR SHARE`: a fold that runs at the same time
  waits for the vote, and a vote after the fold sees `folded`.
- **Events.** Every change writes `vote.cast` (`claim_id`, `user_id`, `kind`, `removed`) to the outbox in the same
  transaction. The value is never in the event or in a log line.
- **Dislike (CI-O-002).** `dislike` is a second value of kind `like`, not a third kind: one row per user and kind
  stays, so like and dislike replace each other through the same upsert and can never both be set, and `removeLike`
  deletes either. `vote.cast` carries `kind: like` for both (no value, as before). The rate limit, the AI and ban
  refusals, E33, E34 and the cache drop apply unchanged. `ClaimStats.dislike_count` and `MyVotes.dislike` are always
  sent (0 / false when there are none; `NoStats`, `NoVotes`), so a client does not have to tell "none" from "an
  older server". A change between like and dislike is participation for the hot score as a changed credibility vote
  is: it moves the latest `updated_at`, but it is no new row, so the vote count of the window does not grow, however
  often it flips (CI-B-009).
- **Three credibility levels (CI-O-003, migration 0009).** `partly_credible` is a third value of kind
  `credibility`; the one row per user and kind stays, so the three values replace each other through the same upsert,
  and the creator refusal, the AI and ban refusals, E33, E34, the rate limit, the idempotency and the cache drop apply
  unchanged. `ClaimStats.partly_credible_count` is always sent (0 when there are none; `NoStats`). A change between
  the three values is participation for the hot score as before, never a new row.
- **Stats (FR-CL-4: within 5 s).** `Reader.Stats` counts the rows: `like_count` and `dislike_count` (value `like` /
  `dislike` of kind `like`), the three credibility counts (`credible_count`, `partly_credible_count`,
  `not_credible_count`; the web bar is each ÷ their sum, CI-O-003), and `participant_count` (distinct users with any vote, a
  dislike included; unchanged by CI-O-002; the web like bar is now `like_count ÷ (like_count + dislike_count)`)
  (`count(*) FILTER …` on the `claim_id` prefix of
  `uq_votes`), so a change is visible as soon as it commits. `Reader.Mine` gives a user's `MyVotes`. Both are in
  `api.go` for `getClaim` (FR-CL-3). The vote does not update the `claims` row (no hot row under concurrent votes);
  `claims.vote_count` (both kinds) is rebuilt every minute by the hot-list job (FR-CL-1), so `ClaimSummary.vote_count`
  lags by up to a minute without the `hot-score-updater` consumer (module claim, NFR-CONS (b)), which recomputes the
  claim on each `vote.cast` within the relay's delay; use `Reader.Stats` for live counts. `Reader.Activity` gives that job, on its transaction,
  per claim: all rows, rows created since the window start, and the latest `updated_at`. The hot score counts
  PostgreSQL rows (distinct users), not `vote.cast` events, which a like/unlike toggle can repeat (CI-B-003).
  `Reader.RecentVoters` gives module claim, for a whole page of claims in one query, the distinct users with a vote
  cast or changed (`updated_at`) since a time: its part of `ClaimSummary.recent_participants` (CI-C-010 (3)). A
  removed like has no row and does not count.
  There is no Redis counter (CI-B-010 (1)): the stats are cached inside the claim page (`yt:claim:<id>`, module claim),
  and `castVote` and `removeLike` drop that entry through `Deps.Pages` (`ClaimPages`, declared in `api.go`, adapted
  from `claim.PageCache` in `cmd/api`) after the commit and before they answer, a replay too. `castVote` therefore
  calls `idempotency.Run` itself instead of `Handle`.
- No second pool connection inside the transaction: the claim read, the upsert, the outbox row and the `MyVotes`
  read all run on the same `tx`.
- **Rate limit (NFR-SEC, CI-B-011 (1)).** `ratelimit.vote_per_user_per_minute` is read before the transaction (a params
  cache miss takes a pool connection); the limit is applied first inside the idempotency function through
  `Deps.Limit` (`RateLimiter`, declared in `api.go`; `cmd/api` passes `claim.Limiter`: Redis sliding window, its wait
  bounded at 200 ms, in-process fallback at half the limit). So only votes that really execute count: a replay of a
  stored answer or a duplicate still in progress never uses quota and never becomes a 429 (replay → same result), and
  a 429 rolls the key back, so the same key works later. "Executes" means the function runs: a request that then
  ends in 404, 409 `CLAIM_FOLDED` or 403 (own credibility vote) has used one unit too (the limit is on attempts).
  `retryAfter` repeats `claim.RetryAfter` because vote may not import claim; both go when the limiter moves to
  `platform` (`docs/deferred.md` row 16).
- **Creator rule (CI-B-003 (1)).** Checked in `Cast` on the claim row read `FOR SHARE` (`ClaimInfo.CreatorID`): no
  extra query.

## Tests

`make test-fr FR=FR-CL-4`: `TestFR_CL_4_*` — unit: `ParseRequest`; integration: cast and change with stats and
events, `removeLike`, E33 (100 parallel identical calls with separate keys, 100 flipping calls, 100 calls with one
key), E34 (table-driven folded claim; a fold that holds the row makes the vote wait and then refuse), refusals (no
token, bad token, banned, AI account, no key, bad body, bad or unknown id), pool of 2 with 12 concurrent requests,
Redis failing every command, no vote value or token in the logs. The harness pool is capped at 10 connections
(`sharedServerConns`): with `testenv.PG`'s 40 the 100-call E33 test could take 40 of the 97 slots of the shared dev
PostgreSQL and get 500 from "too many clients" (SQLSTATE 53300) while other packages or agents ran. `cmd/api`: `TestFR_CL_4_VoteClaimsAdapter_Integration`
and `TestCI_B_001_BannedWritesRefused_Integration` (production wiring). NFR-SEC: `TestNfrSec_VoteForbidden_Integration`
(creator credibility vote and AI account → 403, nothing written); on the production wiring
`TestNfrSec_VoteCommentRateLimit*_Integration`, `TestNfrSec_LimitKeepsReplays_Integration`,
`TestNfrSec_LimitsPoolOfTwo_Integration` (`cmd/api/nfr_sec_limits_integration_test.go`; the vote bodies include a
dislike). Dislike (CI-O-002, `dislike_integration_test.go`): `TestFR_CL_4_Dislike_Integration` (replace both ways,
counts, participants, credibility untouched, repeat writes nothing, `removeLike`, events),
`TestFR_CL_4_E33_ConcurrentLikeDislike_Integration` (100 parallel flips: one row), `TestFR_CL_4_DislikeHotActivity_Integration`
(a flip moves the latest activity, adds no new vote), `TestFR_CL_4_DislikeForgetsClaimPage_Integration` (cache drop);
dislike rows in the E34, refusal and `VoteForbidden` tables; `cmd/api` `TestFR_CL_3_ClaimPageProductionWiring_Integration`
(dislike on `getClaim` through the real cache).

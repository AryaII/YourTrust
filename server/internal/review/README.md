# internal/review — review panels and reviewer votes (agent B, FR-RV-1, FR-RV-2, FR-RV-3)

Tables: `review_panels`, `review_votes` (this module); it changes `claims.verdict_state` only through `claim.Verdicts`
(`claim/api.go`) and reads reviewer eligibility through `account.EligibleReviewers` (`account/api.go`).
Contract: `docs/state-machines.md` §3 (C1, C2, C3) and §2.1 (R1); open questions in `docs/contract-issues.md` CI-B-017.

## Endpoints

| operationId | route | gate | notes |
|---|---|---|---|
| `listAssignedReviews` | `GET /api/v1/reviews/assigned?status=open\|closed` | Required | open: tasks waiting for my vote (oldest first); closed: panels I voted on that closed in the last 7 days. Only `my_decision`; never another reviewer's vote or reason. `dissent_until` and `can_request_arbitration` only for the dissenter. `arbitration_id` is null until a1's interface exists (CI-B-017 (5)). |
| `voteReview` | `POST /api/v1/reviews/{review_id}/vote` | Active, `Idempotency-Key` | `review_id` = `ReviewTask.id` (a `review_votes` row). Not your task 403; AI account 403; unknown 404; voted already or panel closed 409 `ILLEGAL_STATE_TRANSITION`; replay → the first answer. |
| `listClaimReviews` | `GET /api/v1/claims/{claim_id}/reviews` | Optional | FR-RV-2: closed panels only, newest round first; per vote the reviewer `{id, nickname}`, decision, signed reason, `voted_at`. `result` = the panel's own `Decide` outcome (null for C3); `closed_at` = the newest `voted_at` (the closing vote, app clock). A recused reviewer is not listed. Unknown or folded claim 404 by getClaim's rule (`claim.Viewable`: the creator still sees a folded claim); malformed id 400. One read-only REPEATABLE READ transaction, no cache. |

## How it works

- **C1 (open a panel).** `Service.Open(claimID)` in one transaction: lock the claim (`claim.Verdicts.Lock`, `FOR NO KEY
  UPDATE`), check the entry condition (no_verdict, not folded, independent evidence: among the active items ≥
  `review.min_evidence` distinct authors **and** ≥ `review.min_evidence` distinct sources, `claim.Verdicts.Independent`,
  CI-B-018; for the scan
  also evidence created after the newest panel's `created_at`, both app-clock times; `updated_at` is a DB-trigger
  clock and is not used), exclude interested parties (`Conflicts`: creator, every evidence author, earlier
  recusals), read eligible reviewers (human, normal, switch on, reputation ≥ `review.min_reputation` in the domain),
  draw 3, move the claim to `in_review`, insert the panel and 3 tasks, write `claim.status_changed` and
  `review.panel_opened`. Not meeting the condition is a skip, not an error.
- **When C1 runs.** Right after the `createEvidence` commit (`claim.ReviewEntry`, wired in `cmd/api`), never inside the
  evidence transaction: that transaction holds the claim's `FOR SHARE` lock and two of them upgrading to update the claim
  deadlock (40P01). That attempt skips the "newer than the last panel" check (a just-committed item may carry an older
  timestamp). The worker job `review-entry-scan` (`cmd/worker/review_entry_job.go`, every minute, 100 claims, newest
  evidence first, a keyset cursor `(latest, id)` carried between runs so always-skipped claims cannot starve others)
  catches a missed attempt and claims that had fewer than 3 eligible reviewers. Concurrent
  attempts on one claim are serialised by the claim lock; one panel opens (`uq_review_panels_open` backs it up).
- **Weighted draw.** `Draw`: weight `1/(1+open tasks)` (PRD 「待办越少权重越高」), Efraimidis–Spirakis (`u^(1+p)`, the 3
  largest keys win), result in id order so rows and events do not reveal the draw order. The random source is
  injectable (`Deps.Rand`) for tests.
- **Votes (C2, C3, R1).** `Service.Vote` locks the panel row first (`FOR UPDATE OF p`), so the 3 votes of a panel are
  serialised and the third closes it exactly once. A task is voted once (`status = assigned` in `WHERE`); the reason is
  stored signed (10–500 characters, trimmed). `Decide`: two identical non-`insufficient` decisions → C2 (`provisional`,
  `verdict`, `due_at = now + review.provisional_observation_hours`), else C3 (`no_verdict`). R1: exactly 2 of one pole
  and 1 of the other → `dissent_reviewer_id`, `dissent_decision`, `dissent_until = now +
  arbitration.dissent_window_hours`, also in `review.panel_closed`. Lock order panel → claim; C1 takes only the claim.
- **Verdict conditions (FR-RV-3).** PRD 「有权威一手来源加至少 2 条独立证据，或评审员意见一致；不满足时保持「尚无定论」」 is,
  in the contract (§3, CI-001, CI-002): the evidence half opens a review (C1, ≥ `review.min_evidence` active items;
  "authoritative first-hand source" is the reviewers' judgement), and a verdict comes only from C2. Evidence, community
  credibility votes and two votes of three never set `verdict`; a panel without two identical non-`insufficient`
  votes goes back to `no_verdict` with `verdict` and `due_at` NULL.
- **Independent evidence (CI-B-018, decided 2026-12-26).** A source is the link normalised by `lookup.NormalizeURL`
  with `lookup.strip_params` (read before the transaction; a link the normaliser refuses is compared as stored); an
  item with materials and no link is a source of its own; folded items do not count. The rule runs in
  `Service.open`, under the claim lock, so the after-commit attempt (`AfterEvidence`) and the scan (`Scan` → `Open`)
  apply the same rule. The scan's SQL (`ReviewEntryCandidates`) pre-filters on distinct authors and distinct
  **stored** links (a necessary condition: normalisation can only merge links); a claim whose links merge only after
  normalisation is listed and then skipped (`too_few_evidence`), and the keyset cursor keeps it from starving others.
  Claims already `in_review` when the rule changed keep their panel: C1 starts only from `no_verdict`.
- **Voting deadline (CI-B-017 (4)).** C1 sets `review_panels.due_at = opened + review.vote_hours` (72 h; it is the
  `due_at` of `ReviewTask`). `Service.ReplaceLate(panelID)`, in one transaction: lock the panel (`FOR UPDATE`, the lock
  `Vote` takes first), check it is open and `due_at <= now`, mark every reviewer without a vote `recused`, draw as many
  replacements by the C1 draw (same eligibility; excluded: the claim's interested parties, everyone who recused on
  the claim, the panel's members), insert their tasks, `due_at = now + review.vote_hours`, `version + 1`. Lock order
  panel → claim, as in `Vote`. **All or nothing**: with fewer eligible replacements than late reviewers nothing is
  written, the late reviewers keep their tasks (and may still vote), and the next scan tries again (open question CI-B-019); a partial
  replacement would need a deadline per task, and there is one `due_at` per panel. No event (CI-B-017 (4)); no cache to
  drop (the claim page does not show the panel). A vote and the scan on one panel are serialised by the panel lock:
  one wins, the other sees the result (closed panel, or 409 for a recused task). A recused reviewer is never drawn
  again for that claim (`RecusedOnClaim`). The worker job `review-deadline-scan` (`cmd/worker/review_deadline_job.go`,
  every minute, 100 panels, oldest deadline first, keyset cursor `(due, id)` so panels waiting for reviewers cannot
  starve others) runs `ScanDeadlines`. A panel opened before this change has `due_at` NULL: its deadline is
  `created_at + review.vote_hours`, and it gets a stored `due_at` at its first replacement.
- **Hidden votes.** No answer of this module contains another reviewer's decision or reason; `review.vote_cast` carries
  only who voted. The votes of an open panel are never returned to anyone; once the panel closes, `listClaimReviews`
  makes every vote and signed reason public (CI-B-017 (2)).
- **Caches.** After a commit that changed `verdict_state`, the claim page cache is dropped (`claim.PageCache.Forget`);
  ES follows `claim.status_changed` and the `version` bump. Hot list and search read `verdict_state` from PostgreSQL.
- Parameters are read before any transaction (AGENTS.md §8); `review.panel_size` must be 3 (event contract).

## Not built (CI-B-017)

A recusal operation by the reviewer (FR-RV-2 stays `passes: false` until a4's page shows the reasons), a notification to
a replacement reviewer (notifications are not built), `arbitration_id` and the full R2 check (a1's interface).

## Tests

`go test ./internal/review/` (unit: `Decide`, `Draw`, `Conflicts`, `ParseVote`) and
`go test -tags integration ./internal/review/ ./cmd/api/ -run 'TestFR_RV_1|TestFR_RV_2|TestFR_RV_3'` (real PostgreSQL): entry
condition, eligibility and exclusions, too few reviewers, 12 concurrent C1 on 2 connections → one panel, C2, C3 and
no reopen without new evidence, R1 both directions, 12 concurrent votes on 2 connections → closes once, negative
paths (401, 403, 403 ACCOUNT_BANNED, 404, 400, 409, replay), votes hidden until cast, signed reason, the entry scan,
and the production wiring (second evidence → panel → 3 votes → getClaim shows provisional). FR-RV-3: all 27 vote
triples (`verdict_test.go`); evidence and credibility votes alone never decide; every kind of disagreement returns to
no_verdict without verdict, deadline or dissenter; `review.min_evidence` is the parameter
(`verdict_integration_test.go`); independent evidence (`TestFR_RV_3_CountIndependent` in `claim`,
`independent_integration_test.go`): two items by one author, two items with one link, links that differ only by
normalisation, a folded item, materials only, a claim already in review keeps its panel, each on both C1 paths; getClaim shows no_verdict to a guest after a split panel, and credible votes cast through castVote before the
review and after C3 make no verdict (`cmd/api`). FR-RV-2 (`public_test.go`, `public_integration_test.go`): an open panel is
listed to nobody (guest, other user, creator, a reviewer who voted, one who did not), two rounds newest first with C3
`result` null, a closed round listed while the next is open, a replaced reviewer not listed, folded/unknown 404,
creator of a folded claim 200, 400, 401, 12 concurrent reads on 2 connections; the production wiring reads it as a
guest (`cmd/api`). Voting deadline (`deadline_integration_test.go`, `TestFR_RV_1_VoteDeadline_*`, fake clock): `due_at`
set at C1 and listed; 1 ms before the deadline nothing changes, 1 ms after two late reviewers are recused at once and
replaced by eligible non-members, new deadline, no event, recused 409 and unlisted, replacements close the panel; no
candidate → nothing written, the late reviewer may still vote, the next attempt replaces; two late and one
candidate → nothing written, a second candidate → both replaced (all or nothing, CI-B-019); a recused reviewer is
excluded from the next panel (deterministic threshold); a vote racing the scan on 2 connections → exactly one wins
(6 rounds); 12 concurrent scanners on 2 connections → replaced once; the scan (one with `due_at` NULL) before and
after the deadline; the worker registers `review-deadline-scan` (`cmd/worker`).

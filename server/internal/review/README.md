# internal/review — review panels, reviewer votes, final verdicts and their reputation (agent B, FR-RV-1 to FR-RV-5)

Tables: `review_panels`, `review_votes` (this module); it changes `claims.verdict_state` only through `claim.Verdicts`
(`claim/api.go`) and reads reviewer eligibility through `account.EligibleReviewers` (`account/api.go`).
Contract: `docs/state-machines.md` §3 (C1–C9), §2.1 (R1, R2's facts) and §8 (settlement, overturn); open questions in
`docs/contract-issues.md` CI-B-017, CI-B-020, CI-B-021.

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
  replacement would need a deadline per task, and there is one `due_at` per panel. No domain event (CI-B-017 (4)), but one `notification.requested` (`type=review.assigned`, `{panel_id, claim_id}`) per replacement on the same transaction (CI-B-028 (4)); no cache to
  drop (the claim page does not show the panel). A vote and the scan on one panel are serialised by the panel lock:
  one wins, the other sees the result (closed panel, or 409 for a recused task). A recused reviewer is never drawn
  again for that claim (`RecusedOnClaim`). The worker job `review-deadline-scan` (`cmd/worker/review_deadline_job.go`,
  every minute, 100 panels, oldest deadline first, keyset cursor `(due, id)` so panels waiting for reviewers cannot
  starve others) runs `ScanDeadlines`. A panel opened before this change has `due_at` NULL: its deadline is
  `created_at + review.vote_hours`, and it gets a stored `due_at` at its first replacement.
- **Hidden votes.** No answer of this module contains another reviewer's decision or reason; `review.vote_cast` carries
  only who voted. The votes of an open panel are never returned to anyone; once the panel closes, `listClaimReviews`
  makes every vote and signed reason public (CI-B-017 (2)).
- **C4 (final, FR-RV-4).** `Service.Finalize(claimID)` in one transaction: lock the claim `FOR NO KEY UPDATE SKIP
  LOCKED` (`claim.Verdicts.TryLock`, §0 rule 3), check under the lock that it is provisional, `due_at` is set (NULL =
  paused by a review arbitration, C7) and passed, and no active evidence was created during the current observation
  (`due_at − review.provisional_observation_hours < created_at ≤ due_at`; that item waits for C5, FR-RV-5; an item
  after `due_at` neither stops C4 nor is settled; evidence from before a pause is not seen after C8 or C9, CI-B-020
  (6)); then `final` (verdict
  and `due_at` kept: `due_at` is the cut-off of the settled evidence), `claim.status_changed` and
  `reputation.settlement_requested {claim_id, verdict_seq, kind: settle}` in the same transaction; the claim page is
  dropped after the commit. The worker job `review-observation-scan` (`cmd/worker/review_observation_job.go`, every
  minute, 100 claims, oldest `due_at` first, keyset cursor) runs `ScanObservation`. Two scanners, or a scan racing a
  pause: SKIP LOCKED and the re-check under the lock let one win.
- **Settlement (§8).** The consumer group `reputation-settler` (`Settler`, registered in the same worker file) runs
  `Service.Settle`: one transaction holds the `processed_events` row and the reputation changes
  (`account.ApplyReputation`), with the claim read `FOR SHARE` (`claim.Verdicts.Settle`). Rules (`SettleChanges`,
  CI-B-020): +3 `evidence_supported_verdict` once per author whose active item (created ≤ `due_at`) has the stance of
  the verdict (`ref claim`); per cast vote of the deciding panel (the newest closed one) +2 `review_agreed` or −1
  `review_disagreed` (`insufficient` differs; recused: nothing). Every change carries `verdict_seq`, so a redelivered
  event is a duplicate and a second event with the same key writes no row (`uq_reputation_events_dedupe`). A round
  older than the claim's is superseded (C6 settled it on its own transaction before it bumped `verdict_seq`, CI-B-020
  (7)); an unknown claim, a future round and a non-final round are dead letters. Logs carry ids and counts.
- **C5, C6: new evidence reopens the review (FR-RV-5, CI-B-021).** `Service.Reopen(claimID)` in one transaction that
  locks the claim first: C5 for a provisional claim with an active item created during the current observation (the
  window C4 checks; any time, not only before `due_at`: C4 skips such a claim for ever), **suppressed** while a review
  arbitration pauses it (`due_at` NULL, CI-021: the evidence is stored and shown; after C8/C9 only evidence after the
  restart counts); C6 for a final claim with an active item created after `due_at` (the cut-off round n judged). Both
  open a panel by C1's rules (not folded, independent evidence, 3 eligible reviewers; otherwise nothing is written),
  clear `verdict` and `due_at`, write `claim.status_changed` and `review.panel_opened`. C6 first settles round n on the
  same transaction (`settleTx`, deduplicated by key) and then sets `verdict_seq + 1` (`claim.VerdictChange.NextRound`).
  Called after every `createEvidence` commit when C1 skips because the claim has a verdict (`AfterEvidence`), and by
  the worker job `review-reopen-scan` (`cmd/worker/review_reopen_job.go`, every minute, 100 claims, oldest `due_at`
  first, keyset cursor, each claim taken with SKIP LOCKED; `claim.ReopenCandidates` counts only items created at or before the scan's clock). The C6
  superadmin recompute (two-person approval) waits for FR-AD-7.
- **Overturn recompute (§8, FR-RV-5).** C4 of round n+1 compares its verdict with round n's: different → the
  settlement request has `kind: recompute`, else `settle`. Both apply `roundChanges` = C4's rules plus, for an
  overturn, `OverturnChanges` (all keyed by round n+1, old events never edited): −3 `verdict_overturned_author` to the
  authors who hold `evidence_supported_verdict` on the claim (credited, never taken back: `account.HeldEvidenceCredit`),
  −2 `verdict_overturned_reviewer` to the reviewers round n credited with `review_agreed` (ref the old vote), +3
  `overturn_evidence_author` once per author of an active item with the new stance created after round n's deciding
  panel closed (after C9 too: CI-B-021 (3), kept by CI-B-026 (1)). A round that confirms the verdict does not pay a holder
  again (no farming by adding items after the final verdict, CI-B-021 (7)). Round n's deciding panel, verdict and
  cut-off are read from the panels (`previousRound`, CI-B-021 (4), migration 0014): every panel records its verdict
  round (`review_panels.verdict_seq`: C1 and C5 the claim's, C6 the new one) and `closed_at` (set by the closing
  vote); the deciding panel is the round's newest closed panel, its verdict what its votes decided (`Decide`), the
  agreed votes those equal to it, the cut-off its `closed_at`. A deciding panel with a dissenter is read the same
  way: C9 (`FlipVerdict`) writes `review_panels.dissent_upheld_at` on its transaction (migration 0017, CI-B-026 (1);
  a repeated flip keeps the first time), and a panel with it has the dissenter's vote as its verdict; without it (no
  arbitration, or R4 dismissed it) the majority's. The cut-off stays `closed_at` after C9 too (CI-B-026 (1) keeps
  CI-B-021 (3)). Only panels opened before migration 0014 (`verdict_seq` NULL) keep the old reading, the append-only
  `review_agreed` rows round n's settlement wrote (`account.RoundCredits`; `previousRoundFromLedger`). A panel that C9
  flipped before migration 0017 has no `dissent_upheld_at` and is read as its majority: only dev data can have one
  (C9 and 0017 came within days of each other); `make infra-reset` clears it. A C3 in round n+1 is no overturn.
- **Who is not drawn again (CI-B-021 (8)).** A new panel never includes the members of the panel whose verdict it
  judges again (`reexaminedPanel`): for C5 and C6 the claim's newest closed panel, for a C1 in a later round (round
  n+1 ended in C3) round n's deciding panel; only that one panel, not every earlier one. "Members" are every task row
  of that panel: the reviewers who voted, plus the ones replaced after the deadline, who are `recused` and excluded
  from the claim anyway. With fewer than 3 eligible reviewers left nothing is written and the scans try again. When
  round n cannot be read for a C1 in round n+1 (old data without its settlement), nobody is excluded and a warning is
  logged: the draw rule must not keep the claim from ever getting a panel. C6 settles round n in one transaction of its own; only
  the consumer's recompute is batched. `Service.Recompute` (kind recompute) is batched per user: the changes are read in one
  transaction, each user's batch is applied in its own (claim `FOR SHARE`, round checked again), `processed_events`
  last; a run killed halfway is redelivered and the dedupe index makes the applied users no-ops, so the totals equal
  one uninterrupted run (as long as no evidence was folded in between: the rerun reads the evidence again); a C6 that moves the claim on meanwhile settled the whole round (superseded).
- **The claim side of review arbitration (C7, C8, C9; for a1's `arbitration.Reviews`, CI-A-022 (2)).**
  `ArbitrationSide` (`api.go`, `arbitration.go`), all on the caller's transaction, lock order panel → claim:
  `DissentFacts(panelID)` (R2's facts; `ErrPanelNotFound` for an unknown or open panel), `PauseObservation(claimID)`
  (C7: `due_at` NULL), `ResumeObservation(claimID, acceptedAt, now)` (C8: `due_at` = now + observation, the parameter
  read on the caller's transaction), `FlipVerdict(panelID, acceptedAt, now)` (C9: verdict := the panel's
  `dissent_decision`, new `due_at`, `claim.status_changed`; the panel must be the newest closed one), `Forget(claimID)`
  after the caller's commit. C7 and C8 write no event. A claim in the wrong state → `claim.ErrVerdictConflict` (409),
  nothing written. cmd/internal/adapters adapts it to `arbitration.Reviews` (FR-RV-8).
- **C8 and C9 hand over to C5 (CI-B-020 (6), CI-A-027 (3)).** `acceptedAt` is when the arbitration was accepted. An
  active item created after the deciding panel's `closed_at` and at or before `acceptedAt` arrived during the
  observation the arbitration paused: instead of a new 48 h, `due_at` := the creation time of the oldest such item
  (`restartDue`). The item then lies in the window `(due_at − hours, due_at]` that C4 and the reopen scan both read, so
  C4 skips the claim and `review-reopen-scan` (every minute) applies C5 under C1's conditions (with too few eligible
  reviewers nothing is written and it tries again). C5 does not run on the arbitration's transaction: its draw reads
  parameters from the pool and must not fail the arbitration's close. Items created while the arbitration was open
  still do not count; a panel without `closed_at` (before migration 0014, missed by the back-fill) keeps the plain
  restart. `due_at` therefore stays in the past until C5 meets C1's conditions (eligible reviewers, independent
  evidence). Open edge (review of this PR, for the evidence-fold path of FR-MD, which does not exist yet: only tests
  fold evidence today): if the only item of the hand-over window is folded while C5 waits, C4 sees no evidence and
  makes the claim final at once, with no observation of the arbitrated verdict. The fold path must then give a
  provisional claim whose `due_at` is in the past a fresh observation (`due_at` = now + hours, as C8).
- **Read-only exports for module arbitration (CI-A-027 (1)).** `LatestClosedPanel(tx, claimID)` (the newest closed
  panel by round, "" without one, `claim.ErrNotFound` for an unknown claim) and `Panel(tx, panelID)` (`PanelFacts`: the
  claim, the dissenter's vote, the claim's verdict and creator, every reviewer of the panel; `ErrPanelNotFound` for an
  unknown or open panel or one without a dissenter), both without a lock, valid on a read-only transaction. a1 then
  replaces the SQL in `cmd/internal/adapters/reviews.go` with them.
- **Caches.** After a commit that changed `verdict_state`, the claim page cache is dropped (`claim.PageCache.Forget`);
  ES follows `claim.status_changed` and the `version` bump. Hot list and search read `verdict_state` from PostgreSQL.
- Parameters are read before any transaction (AGENTS.md §8); `review.panel_size` must be 3 (event contract).
- **Metric (CI-A-033, `failures.go`).** `state_transition_failures_total{machine,from,to}` counts refused transitions
  of a2's two machines, with state names only as labels: `machine="review"` (the review task, `review_votes.status`)
  for a vote on a `recused` task (`from=recused`, `to=voted`); `machine="claim"` (`claims.verdict_state`) for the third
  vote of a panel whose claim is not `in_review` (`to` = `provisional` for C2 or `no_verdict` for C3, already decided
  by the votes) and for C7, C8 and C9 on a claim that is not `provisional` (`to=provisional`). Not counted (§8): 0
  rows under the lock (a lost race), a second vote on a `voted` task ("already done"), C9 on a panel that is not the
  claim's newest closed one or has no dissenter (not a wrong claim state), and the scans' lost transitions (no 409). One exception, from the review: C8 is also
  reached from module arbitration's due scan (`reviewByDefault` → `closeReview`), and this module cannot tell the
  caller, so a claim that left `provisional` during an open arbitration (an invariant break) is counted on each scan
  run that retries it. The series then shows the break instead of hiding it.
  Module claim answers no 409 `ILLEGAL_STATE_TRANSITION` of its own (its refusals are `CLAIM_FOLDED` and 404), so all
  counting sites are here. Tests: `failures_integration_test.go` and the counter checks in the deadline and
  observation tests.

## Not built (CI-B-017, CI-B-021)

A recusal operation by the reviewer,
`arbitration_id` and the full R2 check (a1's interface), the C6 recompute a superadmin requests (FR-AD-7).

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
FR-RV-4 (`observation_integration_test.go`, `settlement_test.go`, fake clock, fixtures with the tests' own users):
1 ms before the end of the observation nothing, 1 ms after final with the verdict and `due_at` kept, both events, once;
a paused claim never listed nor finalized; evidence during the observation stops C4, older or folded evidence does
not; 12 concurrent C4 on 2 connections → one final, one request; two concurrent scans (clock 400 days back) finalize
the due claims and skip the paused and not-due ones; the rules (per author once, other stance, folded, after the
cut-off, agreed, differed at floor 0, recused); replay → duplicate, same key → no row; 12 concurrent settlements on 2
connections → each change once; unknown claim, future round, not final → dead letter, older round → superseded; C7,
C8 (before and after the restarted deadline) and conflicts on a final claim; C9 rewards the dissenter at C4; R2's
facts and `ErrPanelNotFound`; 6 pauses racing 6 C4 on 2 connections → one or the other (4 rounds); malformed
requests are permanent. `cmd/worker`: both jobs registered and the group on `claim.events`; the outbox envelope
written by C4 settled by the production handler, redelivery changes nothing.
FR-RV-5 (`reopen_integration_test.go`, `reopen_test.go`, fake clock, fixtures with the tests' own users): C5 through
the after-commit path (judged evidence does not reopen, a new item does; in_review without verdict or due_at,
`verdict_seq` kept, round 2 panel, both events, no reputation; again → nothing); suppressed while paused, the pause's
evidence not counted after C8, a later item reopens; folded and too few reviewers write nothing, reviewers appear →
reopened; C6 (an item at the cut-off does not reopen, one after it does; round 0 settled on C6's transaction,
`verdict_seq` 1, late round-0 request superseded and writes nothing); 12 Reopen + 12 round-0 settlements on 2
connections → one panel, round 0 once; the overturn through C4 (`kind: recompute`) and the production handler: the
rules of both rounds, round-0 events unchanged, redelivery and a second request write nothing; a recompute killed
after 3 users resumes to the totals of an uninterrupted twin; 12 concurrent recomputes on 2 connections → each change
once; a confirming round is `kind: settle` without overturn rules and does not pay a holder again; `previousRound`
after C9 with a later C3 panel; the scan skips a locked claim; the reopen scan (clock 400 days back) reopens C5 and
C6 and skips paused and quiet claims; the rules (`OverturnChanges`, `byUser`). `cmd/worker`: `review-reopen-scan`
registered. CI-B-021 (4)(8) (`round_integration_test.go`): six own reviewers through C1 → C5 → C4 → C6 → C4 (the
panels record `verdict_seq` 0, 0, 1 and `closed_at` at the closing vote; C5 draws the other three, C6 leaves out only
C5's panel; round 1's C4 reads round 0 from the panels → recompute); five own reviewers: C5 writes nothing, a sixth
→ reopened without the old members; `previousRound` from the panels alone (verdict, agreed votes, `closed_at`,
panel), a dissent panel from the panel too (majority without `dissent_upheld_at`, the dissenter's vote with it), the
ledger fallback for `verdict_seq` NULL, a panel without a verdict → `errSettlement`. CI-B-026 (1)
(`observation_integration_test.go`): `FlipVerdict` writes `dissent_upheld_at`, a repeat keeps the first time, a
refused or rolled-back flip writes nothing.

# internal/arbitration — bounty and review arbitration (agent A)

Contracts: `docs/state-machines.md` §1 (B13–B16), §2 (A1–A8), §2.1 (R1–R5), §7 (`P-MEDIATE`, `P-COMPENSATE`,
`P-RELEASE`); `api/openapi.yaml` tag `arbitration` and `requestArbitration`; events `arbitration.*` on `bounty.events`
(`review.arbitration_*` on `claim.events` for kind `review`); PRD 3.5, E6–E10, E63, E64.

Tables (owner A): `arbitrations`, `arbitration_members`, `arbitration_rounds`, `arbitration_statements`. Queries in
`queries/arbitration.sql`, generated into `arbitrationdb` by `make gen-sqlc` (never edited by hand). There is no
arbitration event table: B13 writes its `bounty_events` row, and every arbitration change goes to the outbox.

Built so far: FR-AR-1, FR-AR-2 (A2 and A7; outcome `poster` → B15), FR-AR-5 (outcome `taker` → B14,
`P-COMPENSATE`), FR-AR-3 (mediation A4–A6, outcome `mediated` → B16, `P-MEDIATE`), FR-AR-4 for kind `bounty`
(statements A3, the 48 h scans A3d, A4 by deadline, the deciding expiry), FR-AR-6 (recusal A8, E10), FR-RV-8 (kind
`review`: R2–R5, E63, E64; section "Review-dissent arbitration" below).

## Request arbitration, B13 + A1 (FR-AR-1, E6) — `POST /api/v1/bounties/{bounty_id}/arbitration`

`Gates.Active()` (a banned account gets 403 `ACCOUNT_BANNED` first), then `platform/idempotency` (the key is required;
the same key replays the stored 201). One transaction, `Service.Request`:

1. B13 through `Bounties.RequestArbitration` (module bounty's `ArbitrationSide`, adapted in `cmd/api/arbitration.go`):
   lock the bounty row (404) → not the taker, or not `mode=human` → 403 `FORBIDDEN` → `rejected` at or after `due_at`
   → 409 `ILLEGAL_STATE_TRANSITION` (the no-reply scan owns it, CI-A-022 (3)) → rejected → `arbitrating` (409 from any
   other state) with `bounty_events` (`arbitration_requested`, actor the taker) and `bounty.status_changed`. **No
   points move and the poster's balance is never read**: the reward and the 20 % hold were frozen at publish (B1,
   CI-022) and stay frozen.
2. E6: on that 409 the bounty row is now locked by this transaction, so an arbitration created by an earlier request
   has committed and is visible (READ COMMITTED). If there is one the answer is 409 `ARBITRATION_ALREADY_REQUESTED`
   "每个悬赏只能申请一次仲裁" (also after the case closed and the bounty ended), otherwise the 409 stays. A violation of
   the unique key `arbitrations_bounty_id_key` answers E6 as well; any other unique violation is a 500.
3. A1: `arbitrations` row: kind `bounty`, status `accepted`, `requested_by` = taker, `compensation_hold` = the
   bounty's hold, round 0, `due_at` null (A2 sets it).
4. The `arbitration_request` ticket through `Tickets.OpenArbitrationRequest` (tables of module B). Until a2 implements
   it, `cmd/api` wires `NoTickets`, which writes nothing (owner decision 2026-12-26, CI-A-022 (1)).
5. `arbitration.opened` (`{arbitration_id, bounty_id, compensation_hold}`, aggregate and partition key the bounty).

201 with the `ArbitrationView` of the taker. No `config_params` are read, so the transaction uses only its own
connection (AGENTS.md §8). A concurrent second request waits on the row lock, then gets E6.

## Read an arbitration — `GET /api/v1/arbitrations/{arbitration_id}`

Login required. One read-only `REPEATABLE READ` transaction; `Bounties.Parties` and `Users.Nicknames` run on it.
Readers: the parties (kind `bounty`: poster → `my_role=poster`, taker → `taker`; kind `review`: the dissenter) and the
**active** arbitrators (`arbitrator`). Anyone else, a recused arbitrator included (A8: permanent), gets 403
`FORBIDDEN`; an unknown or malformed id 404.

- `members`: nickname, `active`/`recused`, `voted`; `vote` and `reason` null until the case is closed, then each member's vote and signed reason (CI-A-023 (2)).
- `rounds`: `my_response` / `other_response` from the reader's side; an arbitrator or a dissenter sees neither.
- Statements: the applicant's (`requested_by`) and the respondent's (the poster). A reader always sees their own; the
  other party's, and both for an arbitrator, only after the case has left `accepted` and `awaiting_statements`
  (CI-A-022 (4)).
- `allowed_actions`: only what would succeed now (CI-A-012 (2)): `vote` for an active arbitrator who has not voted while
  a kind=bounty case is `deciding`; `mediation_accept` for a party that has not answered the current round of a
  `mediating` case, and `mediation_reject` too while the round's deadline has not passed; `statement` for a party of a
  kind=bounty case without one while the case is `awaiting_statements` and before `due_at`. Recusal ships with FR-AR-6
  and is never offered before its endpoint exists.
- `dissent_decision`: kind `review`, the dissenter's own vote (read through `Reviews.Panel`, no lock); null for kind
  `bounty`.

## Draw the arbitrators, A2 (FR-AR-2) — worker job `arbitration-assign-scan`

`Service.ScanAssign` runs every minute in `cmd/worker` (`arbitration_jobs.go`): every kind=bounty case still
`accepted`, oldest first, paged on `(created_at, id)` so a case that waits cannot starve the others. `Service.Assign`
per case, in its own transaction (parameters read before it opens, AGENTS.md §8):

1. lock the case while it is `accepted` (`FOR UPDATE SKIP LOCKED`; a case another scanner holds, or that has moved on,
   is skipped: two scanners assign once);
2. exclude the poster, the taker and every earlier member of the case (recused ones included); related accounts are
   not excluded, there is no data for them (as CI-B-017 (1)); the conflict of interest of a bounty case is exactly this set (CI-A-023 (1), decided 2026-12-27);
3. `Arbitrators.Eligible` (module B's tables, `cmd/internal/adapters.Arbitrators`): human, status `normal`, reviewer
   and arbitrator switches on, reputation ≥ `arbitration.min_reputation` (80) in the **claim's** domain, ≥
   `arbitration.min_reviews` (5) review votes cast on **closed** panels (reviews completed);
4. fewer than 3 → nothing is written, the case stays `accepted` and the scan logs WARN with
   `alert=arbitration_too_few_arbitrators` on every run (the metric is row 24 of `docs/deferred.md`; an admin's
   assignment, FR-AD-4, is postponed);
5. otherwise `Draw` 3 by weighted random, weight `1/(1+open seats)` where an open seat is an `active` seat without a
   vote in a case that is not `closed` (Efraimidis–Spirakis, the algorithm of the review draw); insert the 3 seats,
   move the case to `awaiting_statements` with `due_at = now + arbitration.statement_hours` (48 h; version in WHERE)
   and write `arbitration.status_changed` (`accepted` → `awaiting_statements`, round 0, `arbitrator_ids` = the three drawn, CI-A-023 (3)).

Scan cost: `ListAssignable` filters `status='accepted' AND due_at IS NULL`, which the partial index
`idx_arbitrations_scan_due` (`WHERE status <> 'closed'`) can serve; the set is small (cases between A1 and A2).

## Vote, A7 (FR-AR-2) — `POST /api/v1/arbitrations/{arbitration_id}/vote`

`Gates.Active()` (403 `ACCOUNT_BANNED`), idempotency (key required; a replay returns the stored answer), then
`ParseVote` (400 `VALIDATION_FAILED`: vote not one of `taker|poster|uphold|dismiss`, reason not 10–1000 characters
after trimming, CRLF turned into LF, a control character other than line break and tab) and `Service.Vote` in that transaction:

1. lock the case row `FOR UPDATE` (404 unknown or malformed); the votes of one case are serialised;
2. the caller holds an active seat of the case, else 403 `FORBIDDEN` (parties, strangers, recused members);
3. a vote of the other kind → 422 `VALIDATION_FAILED` (`ArbVoteRequest`);
4. the case is `deciding`, else 409 `ILLEGAL_STATE_TRANSITION`; a seat that has voted → 409 (votes are never edited);
5. the vote and its reason are stored; if it makes 2 identical votes the case closes (`closed_by=vote`):
   - `poster` → the case is closed (`outcome=poster`, compensation 0, `due_at` null; version in WHERE), B15 through
     `Bounties.CloseArbitration` (`P-REFUND` + `P-RELEASE`: reward and whole hold back to the poster, fee kept), and
     `arbitration.closed` (`ratio` null, `rounds` = the case's round), all in the same transaction;
   - `taker` → B14 (FR-AR-5, below).
   Both go through `closeBounty` (`close.go`), as do A3d (`closed_by=default`, FR-AR-4) and A4 (outcome `mediated`).

## Outcome taker, B14 and `P-COMPENSATE` (FR-AR-5, E9) — `close.go`

The percentages are read **before** the transaction opens (`LoadCompensation`: `arbitration.compensation_pct_taker`
and `arbitration.compensation_pct_arbitrators`, each 0..100 or the request fails with 500 and nothing is written;
`compensation_pct_platform` is not read, the platform takes the remainder). `closeBounty`, in the closing transaction,
holding the case row:

1. outcome `taker` needs exactly three `active` members; they all share the compensation whatever they voted, and
   also when the case closes by default without a vote (CI-019). Anything else is an error and nothing is written,
   so **FR-AR-6 (A8) never leaves a case with two active seats**: a recusal without an eligible replacement is refused
   with an alert and writes nothing (review finding 1; CI-A-026 (2)).
   A failure to read the percentages is carried to this point and fails only a closing taker vote, never a replay,
   a 403 or a vote that does not pay;
2. `Bounties.CloseArbitration` → module bounty's B14: `arbitrating` → `completed`, `P-SETTLE` (reward to the taker)
   and `P-COMPENSATE` of the whole hold (`hold_state=consumed`), split by `ledger.CompensationShares`
   (conventions §3, integer floor, clamped to the hold; a leg of 0 points is left out); it returns the split it paid
   (`BountyPaid`: hold, taker, each arbitrator, platform), whose hold must equal the case's `compensation_hold` and
   whose parts must make up the hold exactly;
3. the case row (CI-A-024, migration 0013): `closed`, `outcome=taker`, `closed_by`, `compensation` = the hold,
   `compensation_taker` = the taker's part, `due_at` null; then `arbitration_members.compensation` = each arbitrator's
   part on the three `active` seats (exactly three rows, else the transaction rolls back); a recused seat keeps 0
   (`ck_arbitration_members_comp`). The platform's part is the rest: `compensation − compensation_taker −
   Σ members.compensation`;
4. `arbitration.closed` (`compensation` = the hold).

Lock order: case row (held by the caller) → bounty row → ledger accounts in ascending id order. A replayed closing vote
returns the stored answer; B14 applied twice is 409 and the posting keys (`bounty:{id}:settle`,
`bounty:{id}:compensate`) post once. The reconciliation models B14 from the recorded split (below, "Offered to other
modules"), never from the ledger; a recorded split that differs from what was paid is reported
(`TestFR_AR_5_SplitRecorded_Integration`, `TestFR_AR_5_WrongSplitReported_Integration`).

## Statements, A3 (FR-AR-4) — `POST /api/v1/arbitrations/{arbitration_id}/statement`

`Gates.Active()`, then `platform/idempotency`; the mediation parameters are read before the transaction (the second
statement opens round 1; a read error fails only that one). `ParseStatement`: `text` 10–2000 characters after trimming,
CRLF → LF, no control characters but line break and tab (400). `Service.State` (`statement.go`), one transaction: lock
the case row (404) → the poster or the taker of a kind=bounty case, else 403 (kind `review`: R3a, below) →
`awaiting_statements` (409) → before `due_at` (at or after it 409, nothing written: A3d decides;
CI-A-025 (3)) → no statement of the caller yet (409; one each, never edited) → insert. The second statement is **A3**:
round 1 at the first ratio with a deadline of `mediation_round_hours`, the case `mediating`, round 1, `due_at` = that
deadline, `arbitration.status_changed` (`openMediation`). The other party's statement stays hidden until both are in.

## The 48 h scans (FR-AR-4, E7, E8) — worker job `arbitration-due-scan`

`Service.ScanDue` runs every minute in `cmd/worker` (`arbitration_jobs.go`): every kind=bounty case in
`awaiting_statements`, `mediating` or `deciding` whose `due_at` has passed, oldest deadline first, paged on
`(due_at, id)`. The parameters are read once per run before any transaction (`LoadDue`; a read error fails only the
cases that need that part). `HandleDue` per case, in its own transaction: the row is taken `FOR UPDATE SKIP LOCKED`
with its state and `due_at <= now` in WHERE (`LockDue`), so a case that another scanner or a party holds is skipped and
one a party has moved on is dropped (§0 rule 3); then the same functions the human actions use:

- `awaiting_statements` → **A3d** (E7): `applicant_defaulted` = the taker has no statement, `respondent_defaulted` = the
  poster has none (`MarkDefaulted`); only the poster defaulted → outcome `taker` (B14, the compensation shared by the
  three arbitrators although none voted, CI-019); otherwise, both missing included → outcome `poster` (B15; CI-018);
  `closeBounty` with `closed_by=default`. No mediation.
- `mediating` → **A4 by deadline** (E8): the silent party is deemed to accept; `closeBounty` with outcome `mediated`,
  `closed_by=mediation` and the current round's ratio (B16), exactly as an acceptance.
- `deciding` → **the deciding expiry** (A7, CI-007; CI-A-025 (4)): every active seat without a vote is retired
  (`recused`, `recuse_reason` = `RetiredReason`, permanent and excluded from later draws), as many replacements are
  drawn as in A2 (`drawSeats`: the parties and every member the case ever had excluded, weighted by open work), and
  `due_at` restarts at now + `deciding_hours`; votes already cast stay; **the scan never decides**. Too few eligible
  users → nothing written, retried next run. A WARN line `alert=arbitration_deciding_expired` either way. No event.

Kind `review` cases: R3d and the deciding expiry (below). Tests (`cmd/api/fr_ar_4_integration_test.go`):
`TestFR_AR_4_Statements_Integration` (visibility, A3, round 1 at 70 %, the event), `TestFR_AR_4_StatementRules_Integration`
(403, 404, 401, 400, 409 before A2, twice, at the deadline; replay), `TestFR_AR_4_E7_PosterDefaulted_Integration` (one
second early nothing; then B14: 200 → taker 220, each arbitrator 6, platform 2; a second run writes nothing),
`TestFR_AR_4_E7_TakerDefaulted_Integration`, `TestFR_AR_4_E7_BothDefaulted_Integration`,
`TestFR_AR_4_E8_DeemedAcceptance_Integration` (70 % in round 1 after the taker's rejection; 60 % in round 2),
`TestFR_AR_4_DecidingExpiry_Integration` (too few: nothing; then two silent seats retired and replaced, never a party or
an earlier member; the vote kept; a new arbitrator's vote closes), `TestFR_AR_4_ConcurrentStatements_Integration` (12
statements on a 2-connection pool: 2 × 200, one round), `TestFR_AR_4_TwoScannersAndParties_Integration` (two scanners
and six late acceptances at once on a 2-connection pool: each case closes once). Unit: `statement_test.go`.

## Mediation, A4–A6 and B16 (FR-AR-3, E8) — `POST /api/v1/arbitrations/{arbitration_id}/mediation`

`Gates.Active()`, then `platform/idempotency`. The mediation parameters are read **before** the transaction opens
(`LoadMediation`: `arbitration.mediation_ratios` must be three of the contract's 70, 60, 50;
`arbitration.mediation_round_hours` and `arbitration.deciding_hours` 1..8760); a read error is carried and fails only
A5 and A6, never an acceptance, a replay or a refusal. `Service.Mediate` (`mediate.go`), in one transaction:

1. lock the case row (404 for an unknown or malformed id);
2. the caller is the poster or the taker of a kind=bounty case, else 403 `FORBIDDEN` (the arbitrators included; the
   dissenter of a kind=review case gets 409: that kind never mediates);
3. the case is `mediating` (else 409 `ILLEGAL_STATE_TRANSITION`); the caller has not answered the current round (one
   answer per party and round, never edited: 409); a **rejection at or after the round's deadline is 409** and writes
   nothing, because the silent party is deemed to have accepted (A4, E8) and a late rejection must not reopen what the
   deadline settled; an acceptance then is taken, as it ends the case exactly as the scan would (CI-A-025 (2));
4. the answer is stored in `arbitration_rounds` (`RespondRound`, `… IS NULL` in WHERE); then
   - `accept` → **A4**: `closeBounty` with outcome `mediated`, `closed_by=mediation`, compensation 0, and the round's
     ratio: module bounty's **B16** (`arbitrating` → `completed`, reason `mediated`) posts `P-MEDIATE` (taker
     `floor(reward × ratio / 100)`, the rest back to the poster, `ledger.MediationShares`) and `P-RELEASE` of the whole
     hold (`hold_state=released`); `arbitration.closed` with `ratio` and `rounds`;
   - `reject` with the other party's `reject` already stored → **A5** (round < 3): round n+1 with the next ratio and a
     deadline of `mediation_round_hours`, the case's `due_at` follows it; **A6** (round 3): `deciding`, `due_at` = now
     + `deciding_hours`; both write `arbitration.status_changed` (`MoveArbitration`, state and version in WHERE);
   - `reject` while the other party has not answered: nothing else; the deadline decides (FR-AR-4's scan, E8).

Lock order: case row → bounty row → ledger accounts. Keys `bounty:{id}:mediate`, `bounty:{id}:hold_release` post
once. The reconciliation models B16 (`cmd/worker/reconcile`): `bounty.UserSums` counts a mediated bounty's reward as 0,
`bounty.MediatedBounties` lists it and `arbitration.MediatedRatios` (this package's `api.go`, read-only, on the
caller's transaction) gives the accepted round's ratio, so the taker's part is added out of the poster and into the
taker; a mediated bounty without a mediated case is reported `bounty_unjudged`.

Tests (`cmd/api/fr_ar_3_integration_test.go`; cases reach round n of `mediating` through a fixture, the real A3 path is
tested in FR-AR-4):
`TestFR_AR_3_AcceptRound1_Integration` (100 → 70 / 30 + hold 20; events; reconciliation clean),
`TestFR_AR_3_RejectThenAccept_Integration` (15 at 70 % → 10 / 5), `TestFR_AR_3_RoundsThenDeciding_Integration` (A5 at
60 % and 50 %, A6, no point moves, then `vote` is offered), `TestFR_AR_3_AcceptRound3_Integration` (15 at 50 % → 7 / 8),
`TestFR_AR_3_WhoMayRespond_Integration` (403, 404, 401, 400, 409 not mediating, 409 second answer, replay),
`TestFR_AR_3_E8_DeadlinePassed_Integration`, `TestFR_AR_3_ConcurrentAnswers_Integration` (12 acceptances on a
2-connection pool: one 200, eleven 409, one `P-MEDIATE`), `TestFR_AR_3_ReconcileMediated_Integration` (a ratio changed
by hand shows exactly the 10-point gap on both sides). Unit: `mediate_test.go` (`LoadMediation` bounds,
`ParseMediation`, `allowed_actions`), `bounty` `TestFR_AR_3_B16*`, `ledger` `TestFR_AR_3_*` (property test over
200 000 rewards and ratios: taker part + poster part = the frozen reward exactly).

Tests (`cmd/api/fr_ar_5_integration_test.go`): `TestFR_AR_5_E9_VoteTakerWins_Integration` (200 → 20 + 3×6 + 2, the
poster-voting arbitrator paid too), `TestFR_AR_5_E9_SmallestReward_Integration` (10 → 1 + 0 + 1, two legs),
`TestFR_AR_5_ReplayedClosePostsOnce_Integration`, `TestFR_AR_5_ConcurrentTakerVotes_Integration` (12 votes, a
2-connection pool), `TestFR_AR_5_OutcomesKeepInvariants_Integration`. Ledger: `TestFR_AR_5_SharesSumToTheHold` (200 000
random rewards, holds and percentages: never negative, never above the percentage, sum = hold),
`TestFR_AR_5_E9_WorkedExamples`, `TestFR_AR_5_CompensatePostingShape`, `TestFR_AR_5_PostingReplay_PCompensate`.
Bounty: `TestFR_AR_5_B14Postings`, `TestFR_AR_5_B14RefusesBadInput`.

200 with the arbitrator's `ArbitrationView`. Votes stay hidden until the case is closed: before that every answer has
`members[].voted` and a null `vote` and `reason`, for every reader, the voter included; once the case is closed, the
readers of the case (the parties and the active arbitrators; anyone else is 403) see each member's vote and signed
reason under the nickname (A7, CI-A-023 (2)). Lock order everywhere: the arbitration row, then the bounty row (kind
`review`: R3v, below). `ruling` is gone (CI-A-023 (2), dropped by migration 0013).

## Recusal, A8 (FR-AR-6, E10) — `POST /api/v1/arbitrations/{arbitration_id}/recuse`

`recuse.go`. Body `RecuseRequest` (`reason`, 5–500 characters after trimming, CRLF → LF, no control characters but
line break and tab; else 400 `VALIDATION_FAILED`); `Idempotency-Key` required (the same key replays the answer and
draws nobody); a banned account gets 403 `ACCOUNT_BANNED` first. The arbitration parameters (`LoadConfig`: the
eligibility thresholds of A2) are read before the transaction opens; a read error fails only a recusal that would
draw. In the idempotency transaction:

1. lock the case row `FOR UPDATE` (unknown or malformed id → 404);
2. the caller must hold an `active` seat: the parties, a stranger and a recused seat get 403 `FORBIDDEN` — E10, a
   recused arbitrator never re-enters the case (no read, no vote, no second recusal);
3. a case (either kind) that is not `awaiting_statements`, `mediating` or `deciding` → 409
   `ILLEGAL_STATE_TRANSITION`; a seat that has voted → 409 with `details.reason = already_voted` (a cast vote is never
   changed and a recused seat holds none, `ck_arbitration_members_vote`; CI-A-026 (1));
4. draw the replacement as A2 does (`drawSeats`: eligible in the claim's domain, weighted by open workload; the
   parties and every member the case ever had are excluded, the caller included), one seat plus any seat the case is
   already short of three. Nobody eligible → 409 with `details.reason = no_replacement`, a WARN line with
   `alert=arbitration_recusal_no_replacement`, nothing written: a case never drops to two active seats, which B14
   could not pay (CI-A-026 (2));
5. the seat becomes `recused` (`recuse_reason` = the caller's reason), the replacement gets an `active` seat, the case's
   `version` goes up by one; status and round stay. In `awaiting_statements` and `mediating` `due_at` stays (the
   parties' deadline; `TouchArbitration`); in `deciding` it is the arbitrators' voting deadline and restarts at now +
   `arbitration.deciding_hours` (read before the transaction; `MoveArbitration` deciding → deciding), as for the
   deciding expiry's replacements, so a replacement is never retired as idle minutes after it was seated (review
   finding 1). 200 `{"ok": true}`.

No event and no ledger posting (a panel change is no state change, as the deciding expiry, CI-A-025 (4)). Lock order:
the case row only. `allowed_actions` offers `recuse` to an active arbitrator who has not voted while a kind=bounty
case is `awaiting_statements`, `mediating` or `deciding` (whether a replacement is eligible is known only when one is
drawn, CI-A-026 (3)). A recused seat keeps `compensation` 0 when the case later closes for the taker.

Tests (`cmd/api/fr_ar_6_integration_test.go`; replacements are drawn among the test's own users through
`scopedEngine`, so the shared database's arbitrators are never drawn):

- `TestFR_AR_6_E10_RecuseAndReplace_Integration`: 200, the seat recused with the trimmed reason, the replacement seated,
  state/round/due_at kept and version + 1, nothing posted and no event; the key replays; the recused arbitrator gets
  403 on a second recusal, on reading and on voting; the replacement is offered `vote` and `recuse` in deciding.
- `TestFR_AR_6_E10_RecusedNeverDrawnAgain_Integration`: A → D, D → E with A still allowed but never drawn; then nobody
  is left: 409 `no_replacement`, nothing written.
- `TestFR_AR_6_E10_RecuseRules_Integration`: guest 401, malformed and unknown id 404, poster, taker and stranger 403,
  reason too short or too long (also > 500 as sent but ≤ 500 trimmed) 400, no `Idempotency-Key` 400
  `IDEMPOTENCY_KEY_REQUIRED`, an accepted case (no seat) 403, a voted seat 409 `already_voted`, a recusal one hour
  before the deciding deadline restarts `due_at` at now + `deciding_hours`, a closed case 409, a banned arbitrator
  `ACCOUNT_BANNED`; refusals write nothing.
- `TestFR_AR_6_OneVotePerSeat_Integration`: a recusal in deciding after one vote; the replacement's vote closes for the
  taker; no seat holds two votes, the recused seat has no vote and compensation 0, the three active seats get 6 each,
  the parties and the four members (six users) reconcile clean.
- `TestFR_AR_6_E10_ConcurrentRecusals_Integration`: 12 recusals on a pool of 2 connections: 3 × 200, 9 × 403, three
  recused and three active seats.
- `TestFR_AR_6_OneConnection_Integration`: `Recuse` completes on a pool of 1 (no second connection, AGENTS.md §8).
- Unit: `TestFR_AR_6_ParseRecuse`, `TestFR_AR_6_Recusable`.

## Review-dissent arbitration, kind `review` (FR-RV-8, E63, E64) — `POST /api/v1/claims/{claim_id}/review-arbitration`

`docs/state-machines.md` §2.1 R1–R5 and §3 C7–C9. The claim side is module B's (`review.ArbitrationSide`), reached
through the `Reviews` interface of `api.go` and adapted in `cmd/internal/adapters/reviews.go`. No points, no hold, no
mediation; events `review.arbitration_*` on `claim.events` (aggregate and partition key the claim).

**R2, request** (`Gates.Active()`, idempotency key required, no body; `Service.RequestReview` in `review.go`), one
transaction:

1. the claim's newest closed panel (`Reviews.LatestClosedPanel`, no lock; unknown or malformed claim 404; none → 403);
2. `Reviews.DissentFacts` locks that panel `FOR UPDATE` and then the claim `FOR NO KEY UPDATE` (B's lock order), so a
   concurrent C4, C5, a second request or a vote waits; the time is read again after the locks;
3. the caller is not the panel's dissenter (or the panel has none: a third vote `insufficient`) → 403 `FORBIDDEN`
   "已过申请期或无申请资格" (E63);
4. the panel already has a case (open or closed) → 409 `ARBITRATION_ALREADY_REQUESTED` "已申请过异议仲裁，不能重复申请";
   the unique key `arbitrations_panel_id_key` answers the same;
5. `now > dissent_until` (at `dissent_until` exactly it is accepted: R2 "now ≤ dissent_until"), the claim not
   `provisional`, or the panel no longer the newest closed one → 409 `DISSENT_WINDOW_CLOSED` "已过申请期或无申请资格";
6. A1: the case row (kind `review`, `accepted`, claim, panel, `requested_by` = the dissenter), the ticket (`NoTickets`
   today), C7 through `Reviews.PauseObservation` (`claims.due_at = NULL`, verdict unchanged, B's `version + 1`) and
   `review.arbitration_opened {arbitration_id, claim_id, panel_id}`.

201 with the dissenter's view (`my_role=dissenter`, `dissent_decision`). After the commit the handler calls
`Reviews.Forget(claim)` (the claim page shows the observation). A newer closed panel makes the old dissenter a
non-dissenter of the panel R2 judges, so that case answers 403, not 409.

**R3** (the A2 scan): the same draw, excluding the panel's three reviewers (the dissenter among them), the claim's
creator and every earlier member; the reputation is counted in the claim's domain. `due_at` = now +
`statement_hours`; `review.arbitration_status_changed` with `arbitrator_ids` = the three drawn (only on this transition, CI-A-027 (2)). A8 and the
deciding expiry use the same exclusions (`conflicts` in `review.go`).

**R3a** (`submitStatement`, `stateReview`): only the dissenter (anyone else 403), while `awaiting_statements` and
before `due_at` (409 otherwise), once; the statement moves the case to `deciding` with `due_at` = now +
`deciding_hours`. `respondMediation` is 409 for the dissenter (kind `review` never mediates). **R3d (E64)** (the due
scan, `reviewByDefault`): at `due_at` without a statement → `applicant_defaulted`, `closed` `dismissed` by `default` →
R4. **R3v** (`voteArbitration`): `uphold` / `dismiss` (a bounty vote is 422); 2 of 3 close the case.

**Closing** (`closeReview`, in the closing transaction): the case row (`closed`, `due_at` cleared, state and version
in `WHERE`); then `upheld` → R5 through `Reviews.FlipVerdict` (C9: verdict := the dissenter's vote, B writes
`claim.status_changed`), `dismissed` → R4 through `Reviews.ResumeObservation` (C8: no claim event); both restart the
48 h observation at now and get the time the case was accepted (`arbitrations.created_at`, CI-B-020 (6)); then
`review.arbitration_closed {…, outcome, closed_by, verdict}` with the verdict after the case. A claim B refuses
(`ErrVerdictConflict`) is 409 `ILLEGAL_STATE_TRANSITION` and rolls everything back. The vote handler and the due scan
drop the claim page after the commit. Lock order: the case row, then the panel (C9), then the claim.

Open: module B's `ResumeObservation` and `FlipVerdict` do not take the acceptance time yet; the adapter drops it until
they do (CI-A-027 (3)). `LatestClosedPanel` and `Panel` are read-only SQL in the adapter until B exports them
(CI-A-027 (1)).

Tests (`cmd/api/fr_rv_8_integration_test.go`, fixtures: a provisional claim with a closed 2:1 panel written by SQL, the
rest through the endpoints and the scans):

- `TestFR_RV_8_Request_Integration`: both directions; the case row, C7, the exact event, the replay, who reads.
- `TestFR_RV_8_E63_Refusals_Integration`: every refusal above with its code and E63 text, nothing written; the
  `dissent_until` boundary; once per panel, also after the close.
- `TestFR_RV_8_E63_ConcurrentRequests_Integration`: 12 requests on a 2-connection pool → one 201, eleven 409.
- `TestFR_RV_8_Assign_Integration`: the panel and the creator are eligible and never drawn; too few → stays
  `accepted`; the event's exact keys; the dissenter is offered `statement`, an arbitrator `recuse`.
- `TestFR_RV_8_Statement_Integration`: R3a, 403 for anyone else, 409 twice, mediation 409.
- `TestFR_RV_8_UpheldFlipsVerdict_Integration` (both directions), `TestFR_RV_8_DismissedKeepsVerdict_Integration`
  (replayed closing vote writes nothing more): the claim's verdict, state and `due_at`; events; votes published after
  the close; no ledger entry for anyone involved.
- `TestFR_RV_8_E64_StatementTimeout_Integration`: one second early nothing; at the deadline a statement is 409 and two
  concurrent scans close the case once; R4 on the claim.
- `TestFR_RV_8_RecuseAndExpiry_Integration`: A8 and the deciding expiry with R3's exclusions; the scan never decides.
- `TestFR_RV_8_PanelArbitrations_Integration`: the two functions for B, on the pool and on a transaction; the
  adapter's `Panel`.
- `TestFR_RV_8_ConcurrentWrites_Integration`: on a 2-connection pool, 12 statements (one 200) and then 12 uphold
  votes of the three arbitrators (two 200, one close, one event of each kind, the verdict flipped once).
- `TestFR_RV_8_ClaimMovedRollsBack_Integration`: B refuses C8 (the claim is no longer provisional) → the closing vote
  is 409 and neither the vote, the close nor an event is written.

Mutation check: dropping the panel reviewers from the exclusions fails `Assign` and `RecuseAndExpiry`.

## My cases — `GET /api/v1/arbitrations?role=arbitrator|party` (`list.go`; CI-B-025 (1))

`ParseListFilter` checks the query before any database work: `role` is required and must be `arbitrator` or `party`;
`page` ≥ 1, `page_size` 1–50 (default 20); every bad field in one 400 `VALIDATION_FAILED`. Login required (401). One
read-only REPEATABLE READ transaction, so `total` and the page are one snapshot.

- `role=arbitrator`: every case the caller is or was a member of (`idx_arbitration_members_arbitrator`). A recused member
  sees the row (`pending` false), but `getArbitration` still refuses it (A8). `pending` = an active member who has not
  voted while the case is `deciding` (the `vote` allowed action).
- `role=party`: the cases the caller requested (`requested_by`: the taker of kind bounty, the dissenter of kind review)
  and the kind bounty cases of the bounties the caller published (`bounty.ArbitratedPostedBy`: this module has no
  poster column). `my_role` is `taker`, `poster` or `dissenter`. `pending` = what the party's `allowed_actions` would
  offer: a statement while the case awaits statements, before `due_at`, if it has none; an answer to the current round
  of a mediating case it has not answered.
- Order: `pending` first, then `created_at` and `id` descending. `title` is the title of the claim the case is about:
  the case's own claim (kind review) or the bounty's (`bounty.ClaimIDsOf`), read through `Claims` (module B's table).

`PendingCounts(ctx, q, userID, now)` in `api.go` counts the same pending rows, per list, for module B's
`UserMe.pending_as_arbitrator` and `pending_as_party` (CI-C-017 (5); B must not read these tables);
`Pending.Total()` is `pending_arbitrations`. A user who is a member of one case and a party of another counts in
both; a case counts once, in the caller's role in it. It is read-only and lock-free on a `Querier` (the pool, or the
caller's transaction). Its SQL (`CountPendingCases`, two columns) repeats the conditions of the two list queries;
`TestFR_AC_7_ListMyArbitrations_PendingCount_Integration` checks that each count agrees with its list. The old
`PendingCount` (the sum) stays until a2's account interface moves to `PendingCounts`; the owner then removes it.

Plans on the test database (3 107 cases; `role=party` re-measured at 3 671). `role=arbitrator` uses the member index:

```
Limit -> Sort (a.created_at DESC) -> Nested Loop
  -> Index Scan using idx_arbitration_members_arbitrator on arbitration_members m  Index Cond: (arbitrator_id = ...)
  -> Index Scan using arbitrations_pkey on arbitrations a  Index Cond: (id = m.arbitration_id)
```

`role=party` (and the party count of `PendingCounts`) uses `idx_arbitrations_requested_by` (migration 0018,
CI-A-029 (2)) and the unique key on `bounty_id`, combined by a bitmap OR; before 0018 it was a full scan:

```
Limit -> Sort (created_at DESC, id DESC) -> Bitmap Heap Scan on arbitrations a
  Recheck Cond: ((requested_by = ...) OR (bounty_id = ANY (...)))
  -> BitmapOr
     -> Bitmap Index Scan on idx_arbitrations_requested_by  Index Cond: (requested_by = ...)
     -> Bitmap Index Scan on arbitrations_bounty_id_key  Index Cond: (bounty_id = ANY (...))
```

## Offered to other modules (`api.go`)

For module B (CI-B-017 (5)), read-only and lock-free on a `Querier` (the pool or the caller's transaction):
`PanelArbitrations(ctx, q, panelIDs) (map[string]string, error)` (panel → arbitration id, for
`ReviewTask.arbitration_id`) and `PanelHasArbitration(ctx, q, panelID) (bool, error)` (R2's "no arbitration for this
panel yet", for `can_request_arbitration`). Malformed ids are skipped.

`ForBounty(ctx, tx, bountyID) (string, error)`: the arbitration id of a bounty, `""` when none; read-only, on the
caller's transaction. Module bounty uses it for `BountyDetail.arbitration_id` (through its own `Arbitrations`
interface, filled in `cmd/api`).

For the reconciliation (`cmd/worker/reconcile`), all read-only on the caller's transaction (the job's REPEATABLE READ
snapshot; AGENTS.md §8):

- `MediatedRatios(ctx, tx, bountyIDs)`: the accepted round's ratio of each mediated case (B16).
- `CompensationSplits(ctx, tx, bountyIDs) (map[string]CompensationSplit, error)` (CI-A-024): for each bounty whose case
  closed for the taker (B14), `compensation`, `compensation_taker` and Σ `arbitration_members.compensation`;
  `Platform()` is the rest. The reconciliation takes the taker's and the arbitrators' parts out of the poster, counts
  the platform's part as the poster's consumption and credits the taker; a B14 bounty without such a case, a
  compensation that is not the bounty's hold or a negative platform part is `bounty_unjudged`.
- `MemberCompensations(ctx, tx, userIDs) (map[string]int64, error)` (CI-A-024): Σ of each arbitrator's parts over the
  cases closed for the taker (`userIDs` nil = every user), credited to the arbitrator whether or not it has a bounty.

## Needed from other modules (`api.go`, filled in `cmd/api`)

| Interface | Implementation today | What |
|---|---|---|
| `Bounties` | `adapters.ArbitrationBounties{bounty.NewArbitrationSide(...)}` | B13, B14–B16 (with the split paid) and the parties of a bounty, on the caller's transaction |
| `Arbitrators` | `adapters.Arbitrators{}` (temporary read-only adapter, `cmd/internal/adapters`) | A2 eligibility in module B's tables |
| `Reviews` | `adapters.Reviews{review.NewArbitrationSide(...)}` (`cmd/api`, `cmd/worker`) | kind `review`: R2's facts, C7–C9, the claim page (FR-RV-8) |
| `Users` | `account.Directory{}` | nicknames of the arbitrators |
| `Claims` | `arbitrationClaims{}` (`cmd/api`, over `sqlDirectory.ClaimRefs`, CI-040) | claim titles of `listMyArbitrations` (not set in `cmd/worker`) |
| `Tickets` | `NoTickets{}` (a2 implements it, CI-A-022) | the `arbitration_request` ticket, on the caller's transaction |

None of them may take a second pool connection inside the transaction (AGENTS.md §8).

Exception: `list.go` and `PendingCounts` call two read-only functions of module bounty's `api.go` directly
(`ArbitratedPostedBy`, `ClaimIDsOf`; both modules are agent A's, lint-deps allows `api.go` names). `PendingCounts` is
called by module account, which cannot hand this module an adapter, and needs the poster of a kind bounty case.

## Tests

`cmd/api/fr_ar_1_integration_test.go` mounts module bounty and module arbitration with the production wiring
(`withArbitration`) and drives each bounty through the real endpoints (publish, take, submit, B9, reject):

- `TestFR_AR_1_RequestArbitration_Integration`: the poster's available balance is 0 and the request still succeeds; no
  balance moves and no ledger txn is written; the case row, the bounty event and both outbox payloads exactly; the
  bounty detail shows `arbitration_id` to poster, taker and another user and no longer offers the action; both parties
  read the case. Every body is checked against `ArbitrationView` in `api/openapi.yaml`.
- `TestFR_AR_1_E6_SecondRequestRefused_Integration`: the same key replays the 201; a new key gets E6; nothing written.
- `TestFR_AR_1_E6_ConcurrentRequests_Integration`: 12 requests with 12 keys on a 2-connection pool: one 201, eleven
  E6, one case and one event of each kind.
- `TestFR_AR_1_E6_AfterTheCaseClosed_Integration`: after the case closed (bounty `refunded` or `completed`, set in a
  rolled-back transaction until B14–B16 exist) a new request is still E6, not 409 `ILLEGAL_STATE_TRANSITION`.
- `TestFR_AR_1_E6_UniqueKeyIsE6_Integration`: the unique key on `bounty_id` is `arbitrations_bounty_id_key`, the only
  unique violation the service maps to E6 (any other is a 500).
- `TestFR_AR_1_OnlyTheTaker_Integration`: poster and another user 403, guest 401, no key 400, banned taker 403
  `ACCOUNT_BANNED`; nothing written; then the control succeeds.
- `TestFR_AR_1_IllegalStates_Integration`: 404 for unknown and malformed ids; 409 from `in_progress`,
  `pending_acceptance` and `refunded` (B12), not E6, nothing written.
- `TestFR_AR_1_ResponseWindow_Integration`: at `due_at` the request is 409, not offered, and the scan refunds; one
  second before, it succeeds and the scan leaves the arbitrating bounty alone.
- `TestFR_AR_1_AIBountyForbidden_Integration`: a `mode=ai` bounty (inserted in a rolled-back transaction, as
  `mode=ai` publishing is not built) is 403 for its AI taker, through the whole service path, with nothing written.
- `TestFR_AR_1_GetArbitration_Integration`: who may read (stranger, recused arbitrator, guest, unknown, malformed),
  members with nicknames, statement visibility in `awaiting_statements` and in `mediating`, round answers per role.

`cmd/api/fr_ar_2_integration_test.go` (same wiring; the A2 candidates are the production adapter scoped to the users
each test made, because the shared dev database holds eligible arbitrators of other tests; the cases reach `deciding`
through a fixture `UPDATE`; FR-AR-3's `TestFR_AR_3_RoundsThenDeciding_Integration` takes the real A5 and A6 path):

- `TestFR_AR_2_Assign_Integration`: poster, taker and an earlier recused member are all eligible and never drawn; the
  3 seats, `awaiting_statements`, `due_at` = now + 48 h, version + 1, the exact `arbitration.status_changed`; the
  arbitrators read the case; a second run writes nothing.
- `TestFR_AR_2_TooFewArbitrators_Integration`: 2 eligible → `accepted`, nothing written, the WARN alert; a third
  eligible user → the next scan (page size 1) assigns.
- `TestFR_AR_2_ConcurrentAssign_Integration`: 12 concurrent `Assign` on a 2-connection pool → one assignment.
- `TestFR_AR_2_WeightedByOpenWork_Integration`: a candidate with 6 open seats is drawn far less often (40 draws);
  voted and recused seats are not open work.
- `TestFR_AR_2_Eligibility_Integration`: the unscoped adapter; one user per rule that fails it.
- `TestFR_AR_2_VotePosterWins_Integration`: votes hidden from everyone, 1 : 1 stays open, 2 of 3 `poster` closes:
  balances, `refunded|released`, the bounty event, both ledger keys once, the exact `arbitration.closed`.
- `TestFR_AR_2_TwoVotesClose_Integration`,
  `TestFR_AR_2_VoteReplay_Integration` (same key replays; new key 409, never edited),
  `TestFR_AR_2_WhoMayVote_Integration`, `TestFR_AR_2_VoteValidation_Integration` (400 and 422),
  `TestFR_AR_2_VoteIllegalStates_Integration`, `TestFR_AR_2_ConcurrentVotes_Integration` (12 votes on a 2-connection
  pool: 2 × 200, 10 × 409, one close, one refund, one release).

Unit (`service_test.go`): malformed ids answer without a query; `NoTickets` is the default; round answers by role.
(`vote_test.go`): `ParseVote`, the kind rule (422), the shape and weights of `Draw`, the configuration bounds.
Mutation check: removing the E6 lookup of step 2 fails both E6 tests (409 `ILLEGAL_STATE_TRANSITION` instead).

`cmd/api/fr_ac_7_arbitrations_integration_test.go` (`listMyArbitrations`, `PendingCounts`; the operation is tagged
FR-AC-7, agent B's feature, so the tests carry its id): `Validation` (400 for a missing or unknown role and bad paging,
401 for a guest, `[]` for no case), `BountyParties` (poster and taker, title, pending through accepted, statements and
the deadline), `Mediation`, `ArbitratorOrder` (pending first, paging, a vote clears pending, a recused member sees the
row but not the case), `Review` (the dissenter, then the arbitrators in deciding), `PendingCount` (each count of
`PendingCounts` equals the pending rows of its list, the old `PendingCount` their sum; on a transaction too), `SmallPool` (12 lists on a 2-connection pool), `PastDeadline` (a round past
its deadline and a deciding case past `due_at` stay pending, as `allowed_actions` does; closed → nobody), `PartyOrder`
(poster and taker cases together, pending first, paging). Every 200 body is checked against `ArbitrationPage`.
Unit (`list_test.go`): `ParseFilter` (every bad field in one 400), `PartyRole`.

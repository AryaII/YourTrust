# internal/bounty — bounty state machine and timeout scans (agent A)

Contracts: `docs/state-machines.md` §0 and §1 (B1–B17), §7 (postings), `docs/conventions.md` §3 and §6,
PRD 3.4 / 13.4 (FR-BT-1 … FR-BT-7, E1, E45–E61), `api/openapi.yaml` tag `bounties`, event `bounty.published`.

## State table (`state.go`)

`Rules` is §1 as data: `(from, trigger) → to, reason, actor, postings`. `Lookup` returns `ok=false` for every pair that
is not in the table, which the transition functions turn into 409 `ILLEGAL_STATE_TRANSITION` with nothing written.
Human actions and timeout scans are separate triggers (`accept` / `auto_accept`) because reason and actor differ; they
share one transition function. `state_test.go` checks **every** status × trigger pair against an independent copy of
the table, that terminal states have no exit, that every transition into a terminal state settles the hold
(`P-RELEASE` or `P-COMPENSATE`, rule 6) and that the reason set equals the 20 codes of the contract (`ai_failed`
since FR-BT-11: B3b from `open` and `in_progress`, B8b from `ai_precheck`, all on the trigger `ai_failed`; P-RELEASE is
listed on them as on every refund and builds nothing, since an AI bounty holds nothing).

## Publish, B1 (FR-BT-1) — `POST /api/v1/bounties`

`PublishConfig` reads every `config_params` value **before** the transaction opens: `params.Reader` queries the pool
on a cache miss, and a request that holds its transaction connection while waiting for a second one can exhaust the
pool. Then one transaction, under `platform/idempotency` (same key → one bounty, replay returns the stored 201):

1. Validate the raw JSON (`ParsePublish`): `reward` a bare integer in [10, 10000] (E45; `10.5`, `"100"`, `1e2` are
   400), `deadline` in [now + 24 h, now + 30 d] (E46), `acceptance_criteria` 10–500 characters after trimming, no control characters except line breaks and tabs, `mode`, optional
   `min_reputation` 0–100. All failing fields are listed in `details.fields`.
2. `mode=ai` is accepted since FR-BT-11 (no hold; the earlier 503 `AI_UNAVAILABLE` refusal is gone).
3. `Directory.Claim` on the transaction, claim row `FOR SHARE` (a fold waits for the commit): unknown → 400 (`claim_id`), folded → 409 `CLAIM_FOLDED`.
4. `min_reputation` = explicit value, else the tier of `bounty.min_reputation_tiers`; hold
   T = floor(reward × (10 + 9 + 1) / 100) for `human`.
5. E47: `pg_advisory_xact_lock` per poster, count the poster's bounties of the current **Beijing** calendar day; the 21st
   → 429 `DAILY_PUBLISH_LIMIT` with `Retry-After` = seconds to Beijing midnight. Counted in PostgreSQL, not Redis
   (CI-041). The lock is taken before any ledger account lock.
6. Insert `bounties` (`created_at` from the clock), `bounty_events` (`from_status` NULL → `open`, `published`).
7. `P-PUBLISH` via `ledger.Poster`; `InsufficientFundsError` → 409 `INSUFFICIENT_BALANCE`, `details {required,
   available}` (E1; E48: the account row locks make exactly one of N racers win).
8. Outbox `bounty.published` (payload exactly the 7 schema keys). No `bounty.status_changed` for B1 (CI-042).

## Transitions after B1 (`transition.go`)

`Apply(ctx, tx, b, trigger, actorID, now)` is §0 rule 2 in one place; human actions and the timeout scans call it
(rule 3). The caller first loads the row with `lockForTransition` (`SELECT … FOR UPDATE`, unknown id → 404), so a
concurrent transition of the same bounty waits and then sees the new status. Then, in the caller's transaction:
rule lookup (not in the table → 409 `ILLEGAL_STATE_TRANSITION`, nothing written) → `UPDATE … WHERE id, status,
version` (`version+1`; 0 rows → 409 `VERSION_CONFLICT`) → `bounty_events` row → the rule's postings → outbox
`bounty.status_changed` (5 schema keys). Lock order is always bounty row → ledger accounts (ascending id).
The postings of one rule go through `ledger.Poster.PostAll`, which locks the accounts of **all** of them in one
ascending pass (P-SETTLE + P-RELEASE touch three accounts; locking posting by posting deadlocked two users who are
each other's poster and taker, `TestFR_BT_2_SettleRoleSwapNoDeadlock_Integration`). `Apply` runs in a savepoint:
on any error nothing is left behind even if the caller (a batch scan) commits.

Postings (`rulePostings`): `P-REFUND` (reward only, **the fee is never returned**, FR-BT-2), `P-SETTLE` (needs a
taker; B17 `force_complete` from `open` is refused, CI-045), `P-RELEASE` (skipped when `hold_state='none'`, i.e.
`mode=ai`; sets `hold_state='released'`, which `ck_bounties_hold_terminal` requires for a terminal row). `P-MEDIATE`
and `P-COMPENSATE` return an error until M7.

**Metric (CI-O-010, `failures.go`).** Every refusal of a transition of this machine with 409
`ILLEGAL_STATE_TRANSITION` counts `state_transition_failures_total{machine="bounty",from,to}`: `from` is the bounty's
status (`none` before B1), `to` the state the trigger leads to (every trigger has exactly one,
`TestStateTransitionFailure_TargetsAreUnique`). Counted: the rule lookup and the guards of `Apply` (B7, B8, B8b),
take, submit (also over the submission limit), reject, and the two window-closed 409s (reject after `due_at`,
arbitration request after `due_at`). Not counted: E6 (a request on an `arbitrating` bounty, which the arbitration
module answers with `ARBITRATION_ALREADY_REQUESTED`), `VERSION_CONFLICT`, `BOUNTY_ALREADY_TAKEN` (a lost race, not a
wrong state), 403s, and the ratings' 409s (a rating is not a transition). This module reads no cache of its own, so it
adds no `cache_requests_total` name; the `config_params` reads it makes are counted by `platform/params`.

## Cancel, B4 (FR-BT-2, E2) — `POST /api/v1/bounties/{bounty_id}/cancel`

Under `platform/idempotency` (replay → stored 200 + `Idempotent-Replayed: true`). Lock the row; caller ≠ poster → 403
`FORBIDDEN`; `Apply(TrigCancel)`: only from `open` → `cancelled`, `P-REFUND` + `P-RELEASE`, the 1-point fee stays in
`platform_income`. Any other status → 409 `ILLEGAL_STATE_TRANSITION`. Response `BountyStatusResult {bounty_id,
status, version}`. No `config_params` are read, so the transaction never needs a second pool connection. A bounty
past its deadline that the B3 scan has not reached is still `open` and may be cancelled (CI-045).

## Take, B2 (FR-BT-3, E49 E50 E51 E59 E60) — `POST /api/v1/bounties/{bounty_id}/take`

`take.go`. `bounty.max_in_progress_per_taker` is read before the transaction opens. Under `platform/idempotency`, in
the order of `docs/state-machines.md` B2 (CI-A-001 decision): lock the row (404 for unknown/malformed ids) → not
`open`: a running bounty that has a taker → 409 `BOUNTY_ALREADY_TAKEN` (E49; the row lock turns 100 racers into 1
winner + 99 of these), anything else → 409 `ILLEGAL_STATE_TRANSITION` → `now >= deadline` (the B3 scan has not
expired it yet) → 409 `BOUNTY_DEADLINE_PASSED` → caller is the poster → 403 `CANNOT_TAKE_OWN_BOUNTY` (E59;
`ck_bounties_parties` is the backstop) → `mode=ai` and caller not `kind=ai` → 403 `AI_ONLY_BOUNTY` (E60); `kind=ai`
on a human bounty → 403 `FORBIDDEN` → caller in `excluded_taker_ids` → 403 `TAKER_EXCLUDED` → a human caller's
reputation in the claim's domain below `min_reputation` → 403 `REPUTATION_TOO_LOW` with `details {required, current,
missing}` (E50; `kind=ai` skips it) → per-taker advisory lock (`bounty:take:{taker}`), then the taker's unfinished
bounties (`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`, `arbitrating`, as `idx_bounties_taker_active`)
≥ limit → 409 `TAKER_LIMIT_REACHED` (E51; the AI takes through `ApplyVerifyResult`, where E51 does not apply,
CI-A-028 (2)) → `Apply(TrigTake)`: `open → in_progress`, `taker_id` set,
no posting. Without the per-taker lock, 20 simultaneous takes by one taker ended with 14–16 in progress (limit 3).
Counting every unfinished status closes the old gap where B7 (`ai_precheck → in_progress`) could bring a taker back to
4 running bounties. The `BOUNTY_DEADLINE_PASSED` wording is a draft (CI-A-003).

## Submit evidence, B5 (FR-BT-4, E52 E53) — `POST /api/v1/bounties/{bounty_id}/submit`

`submit.go`. Before any transaction opens (CI-B-032 (a); the order of `platform/idempotency/README.md`): the key, then
`bounty.max_submissions`, then `idempotency.Lookup` (a finished key replays its stored 200, a key bound to another body
gets 422, neither asks the object store), then `ParseSubmit` validates the body (E52: 1–10 items, each with `stance`, a 1–1000-character
`body` after trimming, and at least one of `source_url` (`^https?://` with a host, ≤ 2048) and `material_keys` (≤ 5);
`note` ≤ 1000; all failing fields in `details.fields` as `evidence[i].field`), then `PrepareSubmit` (the unlocked
checks below on a pooled read, then the object store). No pool connection is held while the store answers: a store
that hangs delays only the submissions that carry materials (`TestFR_BT_4_SubmitStoreHangPool_Integration`; numbers in
`docs/perf/entries/20261231-a-ledger-submit-store-outside-tx.md`). Then, inside the idempotency run (`Submit`): lock the row (404) → caller is not the
taker (poster, anyone else, nobody has taken it) → 403 `FORBIDDEN` → status not `in_progress` → 409
`ILLEGAL_STATE_TRANSITION` (a second submit waits on the row lock and sees `ai_precheck`) → `now > deadline` by server
time → 409 `BOUNTY_DEADLINE_PASSED` (E53; `now == deadline` is accepted, B5 says `now ≤ deadline`) →
`submission_count ≥ max` → 409 → `Apply(TrigSubmit)` (`in_progress → ai_precheck`, event, `bounty.status_changed`) →
`bounty_submissions` row (`seq = submission_count + 1`, this taker's n-th submission since B8 resets the counter, evidence stored as given after trimming, `precheck_status
pending`) → `submission_count + 1` → outbox `bounty.submitted {bounty_id, submission_id, seq}`; the
`ai-task-dispatcher` turns it into `ai.precheck_requested` (`events/topics.yaml`; owner open, CI-A-004). Material keys
are checked for shape by `ParseSubmit`, then against the object store in `PrepareSubmit`, outside any transaction
(`Materials.Verify` as the caller, CI-A-004 (4)), and only after an unlocked read of the row passed the 404/403/409
checks above (they are repeated under the lock), so those answers keep their precedence and a refused request costs
no object-store call. A replay returns the stored answer without asking the store. A key that is not the taker's usable object → 400 on `evidence[i].material_keys` (rule
`material_key`); no object store or the store down → 400, rule `unavailable` (submit with a source link instead).
`evidence_refs` stores each item with `material_meta` (`id` minted at submit, `mime`, `size_bytes`, in key order),
which `getBounty` turns into `materials`. Unlike claim evidence (`uq_evidence_materials_object_key`, CI-B-006 (5)),
there is no one-use rule for an object here: the keys live only in this JSON, so a taker may attach the same own
upload to several submissions (ownership is still checked by `Verify`). The store's cause of an `unavailable` is
logged at WARN (no keys).

**Materials interface.** `Materials` (in `api.go`: `Verify`, `DownloadURL`) is this module's view of claim's object
store; `cmd/api/materials.go` adapts `claim.MaterialVerifier` to it (`bountyMaterials`), so bounty never imports claim.
Without it (`Deps.Materials` nil, the worker) the module uses `NoMaterials`: every material is refused.

## Deadline scan, B3 and B6 (FR-BT-4, E2 E3) — `cmd/worker/bounty_jobs.go`

`ExpireDeadlines(ctx, pool, limit)` (`expire.go`), every 30 s in the worker. It lists `open` and `in_progress`
bounties with `deadline <= now` (index `idx_bounties_scan_deadline`) without a lock, paging forward on `(deadline,
id)` so busy or failing rows at the head cannot starve the rest, then gives each its own
transaction: `SELECT … WHERE id AND status IN (open, in_progress) AND deadline <= now FOR UPDATE SKIP LOCKED`, then
`Apply(TrigDeadlinePassed)`: `open → refunded` (`no_taker`) or `in_progress → refunded` (`deadline_missed`), both
`P-REFUND` + `P-RELEASE`, fee kept, actor `system`, outbox producer `server` (the only producer `events/topics.yaml`
lists for `bounty.events`; CI-A-004). A row a request holds is skipped and seen
on the next tick; a row no longer due is not matched, so a second run (or a second worker) changes nothing. One
transaction per bounty keeps the request lock order (bounty row, then its accounts); a batch transaction holding
several posters' accounts could deadlock with a settle. A bounty whose transition fails is reported in the returned
error and the others go on. `ai_precheck`, `pending_acceptance` and `rejected` are not touched by this scan.

## Accept and reject, B10 and B11 (FR-BT-6, E55) — `POST /api/v1/bounties/{bounty_id}/accept`, `/reject`

`accept.go`. `Timing` (`bounty.acceptance_timeout_hours`, `bounty.taker_response_hours`, `bounty.result_public_days`)
is read before the transaction opens and passed to `ApplyWith`, which sets the columns some rules own: B9 and B9b
start the 48 h acceptance timer (`due_at`, B9b also `ai_precheck_skipped`), B10 sets `result_public_at = now + 30 d` (B14 and B16 too, reading the parameter on the caller's transaction in
`CloseArbitration`, CI-A-031 (2)),
B11 stores `reject_reason` and starts the 48 h response timer of FR-BT-7. `due_at` is NULL in every state except
`pending_acceptance` and `rejected`, so leaving them clears it. A rule that needs timing (or B11 without a reason)
refuses to run. `Apply` is `ApplyWith` without effects. `TimingConfig` requires all three parameters to be positive:
one bad value in `config_params` stops B9, B9b, B10 and B11 together (a 500 and a failing scan, not a wrong timer).

- **Accept** (poster only): lock the row (404) → not the poster (the taker included) → 403 `FORBIDDEN` → `ApplyWith(TrigAccept)`:
  only from `pending_acceptance` (else 409 `ILLEGAL_STATE_TRANSITION`), `completed`, `P-SETTLE` (reward to the
  taker) + `P-RELEASE` (hold back; skipped for `mode=ai`), fee kept. Allowed after `due_at` until the scan has moved
  the bounty: the money is the same as the auto-accept.
- **Reject** (poster only): `ParseReject` (reason 10–500 characters after trimming, no control characters except line
  breaks and tabs; 400 `reason`) → lock → 403 → status not `pending_acceptance` → 409 → `due_at` NULL (cannot
  happen after B9 or B9b) → 500, never a silent pass → `now >= due_at` → 409
  `ILLEGAL_STATE_TRANSITION` "验收期已过，系统已视为验收通过" (deemed accepted; CI-A-005) → `ApplyWith(TrigReject)`: `rejected`, no posting.
- **Auto-accept scan** `AutoAccept(ctx, pool, limit)`, job `bounty-acceptance-scan` every 30 s in `cmd/worker/bounty_jobs.go`:
  the same shape as the deadline scan (both now use `scanEach`): unlocked candidate list paged on `(due_at, id)`
  (`idx_bounties_scan_due`), then one transaction per bounty with `FOR UPDATE SKIP LOCKED` re-checking `status` and
  `due_at <= now`, then `ApplyWith(TrigAutoAccept)` (actor `system`, reason `auto_accepted`).
- **E55**: a poster's accept holds the row lock, so the scan skips the row and the next run no longer matches it; a
  scan that holds the row makes the accept wait and then answer 409. One settlement either way.

FR-BT-6 tests: accept (exact balances, event, outbox payload, `due_at` cleared, `result_public_at`), accept of a
`mode=ai` bounty (no release), reject (reason trimmed and stored, `due_at = now + 48 h`, no money moves, not touched by
the scan), 9 invalid bodies (400, nothing written), 403 for taker and stranger, 401/400/404, 409 from all 8 other
states, replay with and without Redis, 12 concurrent accepts (1 × 200 + 11 × 409), 10 rounds of accept racing reject,
the scan (`due_at == now` due, a second later not, second run a no-op), B9b then scan, E55 deterministic both ways,
E55 race 20 rounds (one winner each), reject one second before and exactly at `due_at`, accept after `due_at`, 4
concurrent scans, 12 calls plus a scan on a 2-connection pool. Unit: `ParseReject` (14 cases), `ruleColumns`, and the
timing/reason guards of `ApplyWith`.

## Accept the rejection, B12 (FR-BT-7) — `POST /api/v1/bounties/{bounty_id}/accept-result`

`accept_result.go`. B12 reads no `config_params` (the 48 h timer was set by B11), so the transaction uses only its own
connection.

- **Accept result** (`acceptRejection`, taker only): lock the row (404) → caller is not the taker (the poster, a
  stranger, or anyone while no taker is set, as on `open` and `cancelled`) → 403 `FORBIDDEN` → `Apply(TrigAcceptResult)`:
  only from `rejected` (else 409 `ILLEGAL_STATE_TRANSITION`), `refunded`, `P-REFUND` (reward back to the poster) +
  `P-RELEASE` (hold back; skipped for `mode=ai`), fee kept, nothing to the taker, `due_at` cleared, `reject_reason`
  kept, reason `result_accepted`. Allowed after `due_at` until the scan has moved the bounty: the money is the same.
- **No-reply scan** `AutoAcceptResult(ctx, pool, limit)`, job `bounty-response-scan` every 30 s in
  `cmd/worker/bounty_jobs.go`: same shape as the auto-accept scan (`scanEach`, `ListResponseDue` paged on
  `(due_at, id)`, then `LockResponseDue` with `FOR UPDATE SKIP LOCKED` re-checking `status = 'rejected'` and
  `due_at <= now`), then `Apply(TrigAutoAcceptResult)` (actor `system`, reason `auto_result_accepted`).
- **Race**: the taker's call holds the row lock, so the scan skips it and the next run no longer matches; a scan that
  holds the row makes the call wait and then answer 409. One refund either way.
- B13 (`requestArbitration`, FR-AR-1) is the taker's other choice: module arbitration mounts it and drives B13 through
  `ArbitrationSide` (below). It refuses `now >= due_at` like Reject does (409 `ILLEGAL_STATE_TRANSITION`
  "答复期已过，系统已视为接受验收结果", CI-A-022 (3)), so it never races the no-reply scan into a different end state
  (`arbitrating` vs `refunded`): from `due_at` on the bounty is the scan's. B13 clears `due_at`, so the scan no longer
  matches an arbitrating bounty.

FR-BT-7 tests: accept-result (exact balances, event, outbox payload, `due_at` cleared, E51 slot freed), `mode=ai` (no
release), 403 for poster and stranger, 401/400/404, 409 from the 6 other states that have a taker and 403 from `open`
and `cancelled`, replay with and without Redis, 12 concurrent calls (1 × 200 + 11 × 409), the scan (`due_at == now`
due, a second later not, a due `pending_acceptance` bounty untouched, second run a no-op), both orders deterministic,
20 race rounds (one refund each), accept-result after `due_at`, 4 concurrent scans, 12 calls plus a scan on a
2-connection pool. Unit: the two B12 rules and their postings. Posting replay for B12 is also in
`TestFR_BT_2_FeeNeverRefundedAnyTerminal_Integration`.

## Bounty detail (FR-BT-3, FR-BT-6) — `GET /api/v1/bounties/{bounty_id}` (`get.go`)

Login required (`Gates.Required()`: a guest gets 401 `LOGIN_REQUIRED`; guests see the hall cards only). The parameters
(`DetailConfig`: `bounty.max_submissions`, `bounty.result_public_days`, `bounty.rating_window_days`) are read before the transaction; then one read-only `REPEATABLE READ` transaction: the
row, the timeline (`bounty_events`, oldest first, id on ties) and the submissions come from one snapshot, and the
Directory reads (claim reference, poster and taker nicknames) run on it, never on a second connection. Unknown or
malformed id: 404. The body reuses `detail()`, the builder publish already uses.

- **By viewer** (`my_role`): everyone logged in sees the card, acceptance criteria, the taker, timeline, counters,
  `due_at`, `ai_precheck_skipped` and the hold. The poster also sees every submission and `reject_reason`; the taker
  sees `reject_reason` and only their own submissions (after a reopen, B8, not the earlier taker's); anyone else gets
  `submissions: []` and `reject_reason: null` (CI-A-012 (1)). `precheck_reasons` come from
  `ai_precheck_result.reasons` (`[]` until a pre-check result is stored).
- **Materials** (CI-C-005 (1)): for the poster and the taker, each evidence item with `material_keys` gets `materials`,
  one `MaterialRef` per key in the same order, with a `download_url` signed at read time and valid 15 minutes
  (`Materials.DownloadURL`, local signing, no network and no second connection inside the transaction). Nobody else
  gets submissions until the result is public (FR-BT-9, below), which carries the materials too. Items stored before `material_meta` existed show their keys without `materials`; an item
  whose links cannot be signed (object store unconfigured) is shown without `materials` and logged at WARN, and the
  rest of the page loads (degrade, architecture 11.3).
- **`allowed_actions`** (`viewerActions`): the state table's actions for the role, minus what the action endpoint would
  refuse now: `take` only before the deadline, not for an excluded taker and not on a `mode=ai` bounty; `submit` not
  after the deadline and below the limit; `reject` only before `due_at`; `request_arbitration` (FR-AR-1) only on a
  `mode=human` bounty and only before `due_at` (`accept_result` stays after it). `rate` (FR-BT-8) is not in the state
  table: `Get` adds it for a party of a completed bounty while the window is open and the caller has not rated (never
  for UTrust AI). E50 and E51 stay with `takeBounty`.
- **Ratings** (FR-BT-8): `my_rating`, `their_rating` and `rating_closes_at` for the parties of a completed bounty, null
  for anybody else; see "Service ratings" below.
- **`arbitration_id`** (FR-AR-1): for a bounty in `arbitrating`, `completed` or `refunded`, read through the
  `Arbitrations` interface (`Deps.Arbitrations`, filled in `cmd/api` with `arbitration.ForBounty`) on the read
  transaction; shown to every logged-in viewer (an id only: `getArbitration` lets in the parties and the arbitrators).
- **`my_favourite_id`** (CI-A-029 (1), FR-CL-7): the caller's own favourite of the bounty, whatever the role, through
  `Directory.FavouriteID` (cmd/api: `claim.FavouriteID`, one indexed read on the read transaction); null when not
  saved. Tests: `TestFR_CL_7_GetBountyMyFavouriteID_Integration` here and
  `TestFR_CL_7_BountyDetailMyFavouriteID_Integration` in `cmd/api` (addFavourite → id, other user null, removeFavourite
  → null, bodies against the contract).

- **Public result** (FR-BT-9, CI-A-031): on a `completed` bounty a signed-in reader who is not a party gets the
  accepted submission in full (body, note, `materials` with their 15-minute links and `material_keys`, as the parties
  get them, CI-A-031 (3); `precheck_reasons: []`) from the public time on: `result_public_at`, which every way into
  `completed` sets (B10, B14, B16; CI-A-031 (2)), or, for a bounty completed by B14/B16 before that rule (column NULL,
  no backfill), the time of the `bounty_events` row with `to_status = completed` plus `bounty.result_public_days`
  (`DetailConfig`, read before the transaction). The accepted submission is the completing taker's one with pre-check
  `pass` or `skipped`. Before that time nothing of the result, only the card: `submissions: []` (CI-A-031 (1)).
  The check is a comparison at read time, so there is no expiry job and nothing to repeat. Tests:
  `TestFR_BT_9_*` (the boundary second, only the accepted submission with its materials, refunded never, B14 and B16
  set the column and B15 does not, a NULL column from the completion time, no caller), unit
  `TestFR_BT_9_ResultPublicRule`.

Tests: `TestFR_BT_3_GetBounty*` and `TestFR_BT_6_GetBountyRejectReason_Integration` (poster, taker, other and guest;
every body checked against `BountyDetail` in `api/openapi.yaml`; reject reason by viewer; actions by clock and
exclusion; a new taker after a reopen does not see the earlier taker's submission; 404; `mode=ai`; 12 reads on a
2-connection pool), unit `TestFR_BT_3_GetBountyViewerActions`. The guest matrix in `cmd/api` checks the 401.

## Service ratings (FR-BT-8, CI-O-008) — `POST /api/v1/bounties/{bounty_id}/ratings` (`rating.go`)

The poster and the taker of a `completed` bounty rate each other once each (1–5 stars, optional comment of at most 500
characters, trimmed, blank = none). A rating is never changed or deleted; it touches neither reputation nor points and
is not a transition (no `bounty_events` row, no outbox event).

- **Window**: from the time of the bounty's `bounty_events` row with `to_status = completed` (no column on `bounties`,
  migration 0019) for `bounty.rating_window_days` (7); open while `now < completion + window`.
- **rateBounty**: the window is read before the transaction (`RatingWindow`); then under `platform/idempotency`:
  unknown id → 404; not the poster or the taker → 403 `FORBIDDEN` (UTrust AI, the taker of a `mode=ai` bounty, is rated
  but rates nobody: 403); not completed, window closed, or already rated → 409 `ILLEGAL_STATE_TRANSITION`, nothing
  written. Replay with the same key → the stored 201 `{ok:true}`. Two requests of one caller with different keys: the
  unique `(bounty_id, from_user)` with `ON CONFLICT DO NOTHING` lets one row in; the other gets 409. The bounty row is
  read without a lock: `completed` is terminal.
- **Who sees a rating**: its author always (`my_rating`); the rated user once both have rated or the window is closed
  (`their_rating`); nobody else. `rating_closes_at` for the parties of a completed bounty only.
- **`ServiceRatingOf(ctx, q, userID, window, now) (oapi.ServiceRatingSummary, error)`** in `api.go`, for module
  account's `PublicProfile.service_rating` (B builds the adapter; `window` from `RatingWindow(ctx, params)`, read
  before any transaction). Count and mean (one decimal, half up, integer arithmetic) of the ratings the user may
  already see, so a hidden rating moves neither. One statement: `service_ratings` by `to_user` joined to the
  completion event, by `idx_service_ratings_to_user` (migration 0020, CI-A-031 (4)): from about 15 000 ratings in
  the table the round trip halves, at 150 000 it is 7× shorter (`testdata/service_rating_of.sql`,
  `docs/perf/entries/20261229-a-ledger-service-rating-of.md`).

## Material keys in use, for the clean-up job (CI-O-012 (3))

`ReferencedMaterialKeys(ctx, q, keys) (map[string]bool, error)` in `api.go`: which of `keys` some bounty submission
refers to (`evidence_refs[*].material_keys`; the module keeps material keys nowhere else, arbitration has none). Module
claim's hourly clean-up job wires it in `cmd/` and deletes nothing when it returns an error. One statement for the
whole list: a sequential scan of `bounty_submissions` that expands the stored keys and compares them with the list
(`= ANY`); there is no index on the JSON. Measured once in sandbox a1 (not a §15 case: hourly job): 501 keys against
34 929 submissions, about 108 ms; a join on `unnest(keys)` took about 220 ms (the hash is rebuilt per row), so it was
not taken. Items whose `material_keys` is absent, null or not an array refer to nothing. The answer is a snapshot of
committed submissions: one that is between `PrepareSubmit` and its commit is not in it, which is why the job deletes
only objects older than 24 hours.

Tests: `TestFR_BT_8_*` (once each, replay, 409 on a second key with the first rating unchanged; 403 for a stranger and
UTrust AI; 409 before completion and on a refunded bounty; 404; the window's last second and its end; 400 per field;
visibility on both sides of "both rated" and of the window; the average while a rating is hidden; a third user and no
caller get nulls; 12 concurrent ratings on a 2-connection pool → one 201, eleven 409), unit `TestFR_BT_8_ParseRating`,
`TestFR_BT_8_MeanTenths`.

## Poster's view and taker's view (FR-BT-10)

PRD 3.4: the detail is split by role, and a role that calls the other side's action gets 403. Each action has one
owner (PRD 13.4 状态与权限): the poster cancels, accepts and rejects; the taker submits, accepts the result and
requests arbitration (FR-AR-1, the same role-before-state order in `ArbitrationSide.RequestArbitration`); `take` is for anyone else. Every party endpoint checks the caller's role **before** the state
(`cancel.go`, `submit.go`, `accept.go`, `accept_result.go`), so a wrong role gets 403 `FORBIDDEN` in every state and
learns nothing about what the other side may do now; the poster on `take` is E59 (403 `CANNOT_TAKE_OWN_BOUNTY`, after
the open check, as the contract orders the guards). A former taker after a reopen (B8) is "another user": no
submissions (not even its own), no actions, 403 on the taker's endpoints. `getBounty` follows the same split:
`AllowedActions` never offers a role an action it does not own.

Tests: unit `TestFR_BT_10_AllowedActionsOwnedByRole` (every state × role); `TestFR_BT_10_WrongRoleGets403_Integration`
(9 bounties in 8 states, two of them `pending_acceptance`, reached through the real endpoints and transitions, `open` to `cancelled`; the poster, the taker and another
user each call every action endpoint they do not own: 84 calls, each 403 `FORBIDDEN` with nothing written (bounty, events, outbox, postings,
submissions, every caller's balances), and the count itself is asserted; `getBounty` per caller
offers only its own actions; then each owner's own call still succeeds, accept and reject included); `TestFR_BT_10_ViewsByRole_Integration` (a
rejected bounty seen by poster, taker and another user; a former taker after B8).

## AI pre-check, Go half (FR-BT-5) — B7, B8, B9, B9b and `GET /internal/ai/precheck-input/{submission_id}`

FR-BT-5 is agent D's feature (ai-service decides pass or fail); this module owns the state changes. AI output is
advice: the result only picks one of four rules here.

- **Input for ai-service** (`precheck_input.go`, `api/internal.openapi.yaml` `getPrecheckInput`): mounted by
  `cmd/api/internal_api.go` on `/internal/ai`, behind the shared `X-Internal-Token` check (constant-time, every request
  refused when `AI_SERVICE_TOKEN` is empty; the token is `config.Config.AIServiceToken`, and the API server refuses
  to start when it is set but shorter than 32 bytes, CI-B-012 (3)); not under `/api/`, and Nginx answers 404 for `/internal/`
  (`TestNfrGw_InternalAPINeverRouted`). One read-only query: the submission (any state), its `seq`, the bounty's
  `acceptance_criteria` as `requirements`, the note, and the items in the taker's order with `material_count` (the
  files are not served). `note` and `source_url` are sent as `null` when absent. Unknown or malformed id: 404
  `NOT_FOUND` (`InternalError`). The structs are hand-written; `TestFR_BT_5_PrecheckInputMatchesContract` checks them
  against the YAML.
- **Results** (`precheck.go`), called by the `ai-result-handler` consumer (`cmd/worker/ai_result_job.go`, group of
  `events/topics.yaml` on `ai.results`). One transaction per event: `processed_events` row, bounty row lock, then
  submission row lock (the order Submit uses), the transition (event row, `bounty.status_changed` outbox row), and the
  outcome on the submission (`precheck_status`, `ai_precheck_result` with task id, result, reasons, model, tokens).
  The task of a submission is the column `precheck_task_id` (migration 0007, unique when set).
  - `ai.precheck_completed` pass → **B9** (`due_at = now + 48 h`); fail with `pre_check_count < 2` → **B7**
    (`in_progress`, `pre_check_count + 1`); fail with 2 earlier failures → **B8** (`open`, taker cleared and appended to
    `excluded_taker_ids`, deadline unchanged, submissions kept, `submission_count` and `pre_check_count` reset to 0 so
    the next taker has three submissions of its own; E4, E61, CI-A-013 (2)). `Apply` enforces the
    B7/B8 split on `pre_check_count` itself.
  - `ai.task_failed` with `task=precheck` → **B9b** (`ai_precheck_skipped`, `due_at = now + 48 h`; E54), for any error
    code. The submission is found through `precheck_task_id`, written by `RecordPrecheckTask` (`api.go`), which the
    ai-task-dispatcher (a3) calls when it writes the task (CI-A-013 (1)); an event whose task no submission holds is
    logged and skipped (`ErrPrecheckTaskUnknown`).
  - Applied at most once per submission (CI-D-001 (5)): a duplicate, a replay, an old round, a result from another task
    than the recorded one, a submission that is not the current taker's latest, or a result after the bounty left
    `ai_precheck` is ignored and writes nothing. Ids that do
    not fit together (unknown, other bounty, round ≠ seq) are `ErrPrecheckMismatch` → the consumer skips the message
    (`kafka.Permanent`). Summary, verify and screen results are left alone (no `processed_events` row).
- **Timeout scan** `ExpirePrechecks(ctx, pool, limit)` (`precheck_timeout.go`), job `bounty-precheck-timeout-scan`
  every 30 s in `cmd/worker/bounty_jobs.go` (CI-A-013 (3)): a bounty whose current submission (current taker,
  `seq = submission_count`, written by B5 in the transaction that entered `ai_precheck`) is older than
  `bounty.precheck_timeout_minutes` (60, migration 0007) and still `pending` goes through **B9b** like E54, with
  `error_code = PRECHECK_TIMEOUT` stored. Same shape as the other scans: unlocked candidate list paged on
  `(entered_at, id)`, then one transaction per bounty with `FOR UPDATE SKIP LOCKED` on the bounty and a re-check on
  the locked submission. A result that holds the row wins (the scan skips it and later finds it moved); a scan that
  holds it makes the result wait, which then sees the submission decided and is ignored. A second run or worker is a
  no-op.
- `getBounty` lists submissions by `created_at` (`seq` counts per taker, so it no longer orders several takers').

Tests: `TestFR_BT_5_*` in this package (B9, B7×2 then B8 with the old taker refused and the counters reset, E4 money
still frozen and a new taker, E61 a new taker submits three times with its own seq 1–3 while the old one stays excluded
and each taker sees only its own submissions in `created_at` order, the timeout scan (before/after 60 min, second run,
late result ignored, counted from the current submission), the scan racing 6 results with 6 scans on a 2-connection
pool, the scan holding the row first (forced order), two concurrent scans, E54 for two error codes and a late result, unknown task, `RecordPrecheckTask`, duplicates and stale results,
mismatched ids, 12 concurrent results on a 2-connection pool, the input endpoint), in `cmd/worker` (payload schema,
other events skipped, the handler end to end with `processed_events`) and in `cmd/api` (token check, mounted by
`mountAll`).

## UTrust AI as the taker (FR-BT-11, bounty half) — B3b, B8b (`verify.go`)

`docs/state-machines.md` §1 "AI bounties". `mode=ai` publishes are accepted (B1 without hold: E1 needs reward + 1).
The ai-task-dispatcher and the ai-result-handler in `cmd/worker` (agent D) call, each in their own transaction:

- `RecordVerifyTask(ctx, tx, bountyID, taskID)` (`api.go`, CI-A-028 (1)) in the transaction that writes
  `ai.verify_requested`, on every attempt: `bounties.ai_verify_task_id` (migration 0017) becomes the new task. Only on a
  `mode=ai` bounty in `open` or `in_progress`; `recorded=false` otherwise (do not send the task).
- `Service.ApplyVerifyResult` for `ai.verify_completed` `status=ok`: validate ids (→ `ErrVerifyMismatch`); lock the
  bounty **by `task_id`** (none → ignored, `not_current`; `mode=human`, or a `bounty_id` that is not the task's →
  `ErrVerifyMismatch`); not `open` and not `in_progress` with the AI as taker → ignored (`stale`); a `process` against
  the event schema (optional, absent → `ai_process` null; CI-A-030 (3)), or evidence empty or against the rules of a
  human submission (1–10 items, each with an http(s) `source_url`; CI-A-028 (5)) → **B3b** in the same transaction
  (`ErrVerifyInvalid` never leaves the function); then on `open` B2 as
  the AI user (guards in the contract's order: now < deadline, E59, excluded; neither E50 nor E51 for the AI, CI-A-028
  (2)) and B5; on `in_progress` (the next attempt after B7) B5 alone. Submission written by the same `submitLocked` as
  a human's (row, `submission_count`, `bounty.submitted` → pre-check), `process` in `ai_process`.
- `Service.FailVerifyTask(ctx, tx, taskID, now)` for `status=failed` and for the `ai.task_failed` of a verify task,
  found by `task_id` as well: B3b from `open` or `in_progress` (P-REFUND, fee kept, `reason=ai_failed`,
  `actor_type=system`).
- The pre-check (precheck.go): B7 leaves an AI bounty `in_progress` and `ApplyPrecheckResult` returns
  `PrecheckApplied.NextVerifyAttempt` (the incremented `pre_check_count` + 1, so 2 or 3; 0 for a human bounty, B8b and
  every other rule). The ai-result-handler (`cmd/worker/ai_result_job.go`) then calls its `NextVerify` hook on the
  same transaction with that attempt and the event's reasons as feedback; a3's hook writes `ai.verify_requested` and
  calls `RecordVerifyTask`, and its error rolls B7 back, so B7 and the next request commit together (CI-D-016 (1)).
  A nil hook logs and lets B7 commit alone. The third failure is B8b (refunded, `ai_failed`; B8 is refused on
  `mode=ai`).

Idempotency rests on the column: a task that is not the bounty's current one (an older attempt, a pre-check task, a
task never recorded) is ignored, and applying a task (B5 or B3b) clears the column in the same transaction, so a
redelivery of the same result finds no bounty. Clearing matters after B7: the bounty is `in_progress` again with the
AI as taker, and a redelivered old result would otherwise still be the current task (when no `NextVerify` hook is
wired, or on a replay that arrives before B7's transaction) and submit the same evidence a second time (CI-A-030 (1)). A refused guard is ignored with its reason (`deadline_passed`,
`taker_excluded`) and leaves the task in place. Ignored means nothing written. `bounty_events.note` no longer carries
the task. The caller passes UTrust AI's id `0000000000000000000000YTA1` as `AIUserID` (`docs/conventions.md` §1).
`getBounty` returns `Submission.ai_process` (null for a human's submission), with the optional
`sources_dropped_total` when the event sent it (an integer ≥ the length of `sources_dropped`, else B3b; absent stays
absent; CI-C-018). The reconciliation needs no change: a
refunded bounty freezes nothing and its fee is consumption, whatever the reason.

`GET /internal/ai/verify-input/{bounty_id}` (`verify_input.go`, `getVerifyInput`, CI-D-015 (1)(2)): one read-only
REPEATABLE READ transaction; the bounty's claim and `acceptance_criteria` (`requirements`), the claim's title and
current `evidence_hash` through `VerifyClaims` (cmd/api's `verifyClaims` calls a2's `claim.VerifyFacts` on the same
transaction, CI-A-030 (2): the hash is the one `getClaimEvidenceSnapshot` returns), `claim_text` null (claims have no
body), and `previous_items` = the items of the
submission whose pre-check failed last (`precheck_status='fail'`, newest), `[]` before any return. Any state, any
mode; 404 `NOT_FOUND` for an unknown or malformed id.

Tests: `TestFR_BT_11_*` here (publish `mode=ai` with E1 at reward + 1; ok → B2+B5 with events, outbox, no money,
`ai_process` on `getBounty`, task cleared; human submission `ai_process` null; `RecordVerifyTask` guards, overwrite,
uniqueness; a superseded task's result and failure ignored; replay; B3b from open and from in_progress; the first
result redelivered after B7 ignored, next attempt B5 seq 2; B8b on the third return; B3b/B8b refused on
`mode=human`, B8 refused on `mode=ai`; mismatches; invalid process → B3b (9 cases, from in_progress, a superseded task ignored); invalid evidence → B3b (8 cases, and from
in_progress); deadline guards; E51 not applied to the AI (4 takes); 8 deliveries racing a failure → one winner, 8
`not_current`; 12 results on a 2-connection pool; `getVerifyInput` against the schema, previous items per round, any
state, 404; unit tests of the rules, guards, validators and the `VerifyInput` struct), in `cmd/api`
(`TestFR_BT_11_VerifyInputToken`, `TestFR_BT_11_ServeMountsVerifyInput_Integration`: production adapter, the hash is
accepted by the evidence route) and `TestFR_BT_11_ReconcileAIFailed_Integration` in `cmd/worker` (B3b ×2 and B8b
reconcile to zero; a second refund and a refund-less `refunded` are reported), and `TestFR_BT_11_HandlerNextVerify*` in
`cmd/worker` (a fake hook: called once after B7 with attempt 2 then 3 and the event's reasons, its write committed
with B7, not again on a redelivery; not called on B8b, B9 or a human B7; a hook error rolls back B7 and the
`processed_events` row; 12 results on a 2-connection pool).

## Bounty hall (FR-BT-1, FR-AC-8) — `GET /api/v1/bounties` (`list.go`)

Guest-callable (`Gates.Optional()`: no `Authorization` header is a guest; a header with a bad token is 401
`UNAUTHENTICATED`, CI-044). Card fields only (`BountySummary`); without `mine`, guests and logged-in callers see the
same cards.

- Filters, all optional and combinable; `total` and the pages are those of the filtered list: `status` (none = every
  status, terminal ones included, CI-C-004 (5)); `domain`; `mode` = `human` | `ai` (CI-C-011 (1)); `mine` = `posted`
  (the caller is the poster) | `taken` (the caller is the **current** taker: a taker that B8 excluded loses the bounty
  from its list; B3/B6 keep `taker_id`, so a refunded bounty stays) (CI-O-004).
- `mine` needs a login: a guest gets 401 `LOGIN_REQUIRED` (conventions §7; the contract text says `UNAUTHORIZED`, which
  is no error code: CI-A-021 (3)). A malformed value of any parameter is 400 first.
- `sort` (CI-C-011 (2)): `newest` (default) = `created_at` desc, `id` desc (stable pages when two bounties share a
  timestamp, CI-C-004 (2)); `reward_desc` = `reward` desc, then newest; `deadline_asc` = `deadline` asc, `id` asc. One
  sqlc query per order (`ListBountiesNewest`, `…RewardDesc`, `…DeadlineAsc`, same `WHERE`), so each order can use its
  own index instead of a `CASE` sort key no index matches.
- Enum values are case-sensitive; `page` 1–10000, `page_size` 1–50 (default 20); anything else is 400
  `VALIDATION_FAILED`, one field error each.
- Indexes before migration 0012 (EXPLAIN on ~45 000 bounties, 5 222 `open`, CI-A-021): `status=open` + `newest` → `idx_bounties_list`
  (incremental sort for the `id` tie-break); `+ deadline_asc` → `idx_bounties_scan_deadline` (partial on `open`,
  `in_progress`); `+ reward_desc` → **no index**: bitmap scan of every `open` row and a top-N sort (CI-A-021 (1));
  `mine=posted` → `idx_bounties_poster`; `mine=taken` with an active `status` → `idx_bounties_taker_active`, without a
  status or with an ended one → **sequential scan** or a scan of the whole status (CI-A-021 (2)). The `$n IS NULL OR …`
  filters are planned per call: PostgreSQL keeps the custom plan, the generic one (seq scan) costs far more.
- **Since migration 0012** (CI-A-021 decided): `status=open` + `reward_desc` → `idx_bounties_list_reward`, and
  `mine=taken` without a status (or with an ended one) → `idx_bounties_taker`. Before and after numbers:
  `docs/perf/entries/20261226-a-ledger-bounty-list-indexes.md`. The script is `testdata/explain_list_indexes.sql`,
  in the shape `make perf-queries` reads (CI-D-017 (1); its header has the command; `psql -f` still runs it); run it **only on your own namespace with no tests running**: the `DROP INDEX` holds an
  ACCESS EXCLUSIVE lock on `bounties` until the rollback.
- One read-only `REPEATABLE READ` transaction: `total` and `items` come from one snapshot, and the Directory reads
  (claim title and domain, poster nicknames, one query each per page) run on it, never on a second connection.
- `domain` filter: the claim ids of that domain come from `Directory.DomainClaimIDs` (this module never reads the
  claims table), then `claim_id = ANY(...)`. That list is unbounded: CI-A-011 proposes a better shape.

Tests: `TestFR_BT_1_ListBounties*_Integration` (newest first and every status for a guest and a user, status filter,
the id tie-break across pages, validation, 401 on a bad token, a domain without claims, 12 lists on a 2-connection
pool; `mode`, each `sort` with its tie-break, every combination of `domain` × `status` × `mode` × `sort` against the full list
with `total` and paging, `mine` per value, a user without bounties, other users' bounties never shown, the B8-excluded
and the refunded taker, a guest with `mine`), `TestFR_BT_1_ParseListQueryModeSortMine`,
`TestFR_BT_1_ListMineNeedsLogin` (unit) and `TestFR_BT_1_SQLDirectoryHall_Integration` (the production adapter in a
read-only transaction).

## Auth

`Deps.Gates` (`auth.Gates`, built by `cmd/api/gates.go`). Every write (publish, cancel, take, submit, accept, reject, accept-result, rate) is behind `Gates.Active()`: a banned account gets 403 `ACCOUNT_BANNED` before any idempotency, transaction or money work (CI-B-001, CI-A-002); `cmd/api/banned_integration_test.go` checks each route. Module tests use `authtest.Gates(&authtest.Accounts{})`.

## Cross-module data

**Offered to other modules** (`api.go`): `ClaimBountyIDs(ctx, tx, claimID, now)` for `ClaimDetail.bounty_ids`
(CI-B-004 (2), CI-A-006, owner decisions 2026-12-22). It lists every bounty of the claim that has not ended (`open`,
`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`, `arbitrating`) plus those that reached `completed`,
`refunded` or `cancelled` at or after `now − RecentBountyWindow` (30 days, inclusive), newest first by `created_at`,
then `id`, at most `MaxClaimBountyIDs` (50); the cap applies after the filter, so the oldest listed bounties are cut
whatever their status. An `open` bounty past its deadline stays listed until the B3 scan refunds it (CI-045). `claimID`
must be the canonical uppercase ULID. The end time is the `created_at` of the terminal `bounty_events` row,
written with the domain clock, not `updated_at` (set by a trigger from the database clock). Read-only, on the caller's
transaction (never a second pool connection); unknown or malformed ids give `[]`. Tests: `TestCI_B_004_*` (states,
the 30-day edge, newest first, other claims, empty results, a 1-connection pool) and `TestCI_A_006_*` (every
in-flight status listed, the id tie-break, the 50 cap after the filter).

`TakerOf(ctx, tx, bountyID) (TakerRef, error)` for B's reputation consumer on `bounty.status_changed`
(§8 `bounty_accepted`; CI-B-016 (2), option (a), owner decision 2026-12-26): `TakerRef{TakerID, ClaimID}` of the
bounty's current taker; the domain comes from module claim, composed in `cmd/worker`. Errors to test with `errors.Is`:
`ErrBountyNotFound` (no such bounty, malformed id included) and `ErrNoTaker` (never taken, or reopened by B8). A
completed bounty keeps its taker, so the answer for one is final. Read-only, no lock, on the caller's transaction.
Tests: `TestFR_RV_6_TakerOf*` (named after the consumer's feature; a completed bounty, an open one, missing and malformed ids, B8-reopened, a 1-connection pool).

`PartiesOf(ctx, q, bountyID) (Parties, error)` for the notifications of module claim (CI-B-028 (3)): `Parties{BountyID,
PosterID, TakerID, ClaimID}` of a bounty in any state, `TakerID` "" when it has no taker now (open, reopened by B8);
`ErrBountyNotFound` for an unknown or malformed id. Read-only, no lock, on a `Querier` (the pool or the caller's
transaction). Every `bounty.status_changed` carries the optional `taker_id`: the taker when the event happened (the new
taker on B2, the taker being removed on B8, the bounty's taker otherwise), absent when there was none (B3 `no_taker`,
B4 `cancelled`, B3b from `open`). A consumer of a late or replayed event uses `taker_id`, not `PartiesOf`, for the taker.
Tests: `TestFR_AC_5_BountyPartiesOf_Integration`, `TestFR_AC_5_StatusChangedTakerIDOnAIRules_Integration`, B8 in
`TestFR_BT_5_E61_ThirdFailureReopens_Integration`, and the whole-payload checks of B2, B5, B6, B10–B13, B3/B6 scans.

`UserSums(ctx, tx, userIDs)` for the ledger reconciliation (NFR-CONS, CI-A-008 (2)): per user, as poster Σ `fee`
(consumption), Σ `reward + compensation_hold` of bounties that have not ended (frozen), Σ `reward` of completed bounties
(paid out); as taker Σ `reward` of completed bounties (earned). `CompensatedBounties(ctx, tx, userIDs)` lists the
completed bounties that went through arbitration and were not mediated (B14: `hold_state='consumed'` or a
`to_status='arbitrating'` event) with poster, taker, hold and whether the hold was consumed; the caller adds
`P-COMPENSATE` from module arbitration's recorded split (CI-A-024, migration 0013). `ArbitrationSide.CloseArbitration`
returns that split for B14 (`ArbitrationPaid`, computed by the same `ledger.CompensationShares` call on the same row
and percentages that built the posting). A bounty completed by mediation (B16, a `completed` event with reason `mediated`) counts 0 as paid
and earned: `MediatedBounties(ctx, tx, userIDs)` lists it (id, poster, taker, reward) and the caller adds the
taker's part from module arbitration's ratio (FR-AR-3). B15 (refund + release) is already right. `userIDs` nil =
every user. Read-only, on the caller's transaction (the reconcile job's REPEATABLE READ snapshot);
`cmd/worker/reconcile` passes it to `ledger.Reconcile`. Tests: `TestNfrCons_*` in `cmd/api` and `cmd/worker`,
`TestFR_AR_3_ReconcileMediated_Integration`.

`ArbitrationSide` for module arbitration (FR-AR-1 B13, FR-AR-2 B15, FR-AR-5 B14, FR-AR-3 B16),
built with `NewArbitrationSide(deps)` and adapted to `arbitration.Bounties` by `cmd/internal/adapters.ArbitrationBounties`
(used by `cmd/api` and `cmd/worker`), so neither module imports the other. `RequestArbitration(ctx, tx, callerID, bountyID, now) (ArbitrationParties, error)` is B13 on the caller's
transaction: lock the row (404) → not the taker, or not `mode=human` (CI-024) → 403 `FORBIDDEN` → a `rejected` bounty
at or after `due_at` → 409 (above) → `Apply(TrigRequestArbitration)` (409 `ILLEGAL_STATE_TRANSITION` from any other
state), with its `bounty_events` row and `bounty.status_changed`; no posting, the reward and the hold stay frozen and
the poster's balance is never read (CI-022). The row stays locked until the caller's transaction ends, so A1 is
written in the same transaction and a concurrent request waits, then sees `arbitrating`.
`ArbitrationPartiesOf(ctx, tx, bountyID)` reads poster, taker, claim and hold without a lock (`ErrBountyNotFound`,
`ErrNoTaker`) for `getArbitration` and A2 (the claim's domain counts for eligibility).
For `listMyArbitrations` and `UserMe.pending_arbitrations` (module arbitration calls them directly), read-only and
lock-free on a `bounty.Querier` (the pool or the caller's transaction; module bounty must never import module
arbitration, which imports these): `ArbitratedPostedBy(ctx, q, posterID)` lists the
bounties a user published that reached `arbitrating` (a `bounty_events` row to it; `idx_bounties_poster`), and
`ClaimIDsOf(ctx, q, bountyIDs)` maps bounties to their claims.
`CloseArbitration(ctx, tx, bountyID, ArbitrationClose, now) (compensation, error)` is the bounty side of a closed
case, on the caller's transaction (the one that closes it; the caller holds the arbitration row first, then this locks
the bounty row): outcome `poster` → B15 (`arbitrating` → `refunded`, `P-REFUND` + `P-RELEASE`; returns 0); outcome
`taker` → B14 (`arbitrating` → `completed`, `P-SETTLE` + `P-COMPENSATE` of the whole hold, `hold_state=consumed`;
returns the hold). Both: reason `arbitrated`, actor system, 409 from any other state. B14 needs `Compensation`: the
three arbitrators (distinct, neither party) and the percentages in force at payout, which the caller read before its
transaction; anything missing or wrong builds no posting and writes nothing (`compensatePosting`). The split is
`ledger.CompensationShares` (conventions §3). Outcome `mediated` → B16 (`arbitrating` → `completed`, reason
`mediated`, `P-MEDIATE` of the reward by `Mediation.Ratio` + `P-RELEASE` of the hold, `hold_state=released`; returns
0); a ratio other than 70, 60 or 50, or none, builds nothing (`mediatePosting`); the split is
`ledger.MediationShares`. An unknown outcome returns `ErrUnknownOutcome` before any query. Tests: `TestFR_AR_1_*`,
`TestFR_AR_2_*`, `TestFR_AR_3_*` and `TestFR_AR_5_*` in `cmd/api` (with the production wiring),
`TestFR_AR_2_CloseArbitrationOutcomes`, `TestFR_AR_5_B14Postings`, `TestFR_AR_5_B14RefusesBadInput`,
`TestFR_AR_3_B16Postings`, `TestFR_AR_3_B16RefusesBadInput`.

**Needed from other modules:**

`Arbitrations.ForBounty(ctx, tx, bountyID)` (module arbitration, through `cmd/api`): the arbitration id of a bounty for
`BountyDetail.arbitration_id`, on the caller's transaction; nil leaves the field null.


`api.go` declares `Directory` (claim title/domain/folded, user nickname, taker kind and domain reputation; for the
hall, without locks: `ClaimRefs`, `Nicknames` (delegates to `account.Directory`), `DomainClaimIDs`). Until module B exposes them,
`cmd/api/directory.go` implements it with read-only SQL on the caller's transaction, never a second pool connection (CI-040). Bounty tests use a fake plus `testenv.NewClaim` rows; `cmd/api/directory_integration_test.go` tests the real adapter, including 12 concurrent publishes on a 2-connection pool.

## Tests

```bash
cd server
go test -run FR_BT_1 ./internal/bounty/                                     # unit: state table, tiers, day bounds
go test -tags integration -race -count=3 -run FR_BT_1 ./internal/bounty/    # needs YT_TEST_PG_DSN (+ YT_TEST_REDIS_ADDR)
make test-fr FR=FR-BT-1
go test -tags integration -race -run FR_BT_2 ./internal/bounty/                    # cancel, fee never refunded
make test-fr FR=FR-BT-2
go test -tags integration -race -run FR_BT_3 ./internal/bounty/ ./cmd/api/        # take, E49 E50 E51 E59 E60
make test-fr FR=FR-BT-3
go test -tags integration -race -run FR_BT_4 ./internal/bounty/                    # submit, deadline scan
make test-fr FR=FR-BT-4
go test -tags integration -race -run FR_BT_6 ./internal/bounty/                    # accept, reject, auto-accept scan, E55
make test-fr FR=FR-BT-6
go test -tags integration -race -run FR_BT_10 ./internal/bounty/                   # poster's and taker's views, 403 matrix
make test-fr FR=FR-BT-10
go test -tags integration -race -run FR_BT_5 ./internal/bounty/ ./cmd/worker/ ./cmd/api/  # pre-check results, input API
go test -tags integration -race -run TestNfrConc ./internal/bounty/                # NFR-CONC suite (not reachable by make test-fr, CI-A-007)
go test -tags integration -race -run TestNfrCons ./cmd/api/                       # NFR-CONS part (a): reconcile + replay (CI-A-008)
```

NFR-CONS tests (`cmd/api/nfr_cons_integration_test.go`, PRD 9 一致性, part (a) only: points strongly consistent, call
replay, zero-difference reconciliation; part (b), hot list and stats within 5 s, is B's, CI-A-008). They live in
`cmd/api` because they cross modules (`make lint-deps` lets only `cmd/` use the ledger module's handlers): the ledger
module and the bounty module with the production `sqlDirectory` are mounted on one engine, pool and fake clock; B9
goes through `bountydb.LockBounty` and `Service.ApplyWith`, as the FR-BT-5 consumer will. `TestNfrCons_MixedLoadReconciles_Integration`:
8 posters and 19 takers (8-connection pool) top up through `createTopup` and signed callbacks (every create sent
twice under one key, every callback three times at once, E43; a second order per poster is never paid and its late
callback races the close scan, E44); then every poster runs all 10 M1 paths at once (B3, B4, B6, B10 by hand and by
scan, B12 by hand and by scan, open, in_progress and ai_precheck left in flight; rewards chosen so the hold
truncates), every HTTP step twice under one key and B9 twice; the clock moves to 51 h after the start and the four
timeout scans drain with two workers each. **Run it with `-p 1`** (as CI does): the scans are global, so at +51 h
they would also expire or auto-accept rows that tests of another package create at the same moment, and the "one
more run moves nothing" check could see those rows (`make test-int` has no `-p 1` yet, CI-A-008 (4)). Then all ~320 recorded calls are replayed in order: same status and body (without
`request_id`), `Idempotent-Replayed: true` on keyed calls, and no balance, account version, bounty status, hold or
version, order status, posting, entry, event or outbox row changes; the scans run again and change nothing. Finally the
reconciliation (SQL in the test; `mode=human` bounties and the M1 postings only, anything else is reported as out of
scope) rebuilds each user's available and frozen from paid `topup_orders` and bounty statuses only, and must equal both
the ledger and an independent Go model of the paths (holds written out by hand, not `ledger.CompensationHold`); per
bounty the postings must match the status (live: publish; completed: publish,
settle, hold_release; refunded or cancelled: publish, refund, hold_release) with the hold `held` or `released`; the fee
is credited once and never debited; only paid orders have exactly one credit; Σ frozen of the test's users = Σ (reward
+ hold) of their live bounties; the global invariants hold. Mutation checks by hand: settle paying `reward − 1`, and a
refund that also returns the fee, both fail it. `TestNfrCons_ReconcileCatchesDrift_Integration` proves the
reconciliation detects drift: six kinds written in a rolled-back transaction (cached balance edited, fee returned,
settle posted twice under another key, status completed without postings, order paid without a credit, hold consumed
by arbitration, which is out of M1 scope) are each reported by exactly the checks named in the case, and no other.

NFR-CONC tests (`nfr_conc_integration_test.go`, PRD 9 并发): `TestNfrConc_100Takes_Integration` is the acceptance
check (100 users take one bounty at once on a 10-connection pool, with and without Redis: 1 × 200, 99 × 409
`BOUNTY_ALREADY_TAKEN`, the winner is `taker_id`, one event, one outbox row, no money moved).
`TestNfrConc_ContestedStates_Integration` races every state that has more than one trigger in M1, on a 4-connection
pool, 12 rounds each, many contenders at once: open (10 takes vs 10 cancels), open at its deadline (10 cancels vs 3
expiry scans), in_progress (10 submits), in_progress at its deadline (5 submits vs 3 scans), pending_acceptance before
`due_at` (5 accepts vs 5 rejects) and at `due_at` (5 accepts vs 3 auto-accept scans), rejected at `due_at` (5
accept-results vs 3 scans). Every third round is the plain race; the others give one side a 20 ms head start in turn,
and every winning branch must be reached at least once (without the head start some races were won by the same side
every time, so the other branch was never checked). Every round: exactly one transition leaves the state (one event,
one outbox row, version +1), only the winner's postings exist and each once, the poster's and taker's balances moved by
exactly those postings, every loser has the 409 the contract names. `TestNfrConc_SameKeyBurst_Integration`: 20
identical requests with one key (take, cancel, accept): one execution, one non-replayed 200, every 200 the same body;
with Redis the others are 409 `REQUEST_IN_PROGRESS` or a replayed 200 (when they arrive after the first finished),
without Redis all 20 are 200 (the `idempotency_keys` row makes them wait and replay).
`TestNfrConc_MutualAccepts_Integration` is the lock-order check: two users are each other's poster and taker and both
accepts start at once, 20 rounds; with the union lock of `PostAll` removed it fails (checked by hand), with it both
are 200 every round. `TestNfrConc_RingLifecycles_Integration` is the small-pool liveness check: 16 users in a ring run
publish → take → submit → B9 → accept at the same time on a 4-connection pool; all complete and each user ends at
funding − fee with nothing frozen. Scan contenders report the scan's error text; a scan walks every due row of the
namespace, so a broken row left by another test would fail these cases too (as in the other scan tests).

FR-BT-4 tests: a submit (exact submission row, event, both outbox payloads, no money moves), E52 in the parser (27
cases) and through the API (nothing written), E53 (at the deadline accepted, a second later 409, then refunded by the
scan; 10 rounds of submit racing the scan at `now == deadline`: exactly one wins), 403 for the poster, another user and
an untaken bounty, 401/400/404, replay with and without Redis, 409 from every other status and at the submission limit,
resubmit after a B7 return (seq 2), 10 concurrent submits (1 × 200 + 9 × 409), 12 submits plus a scan on a
2-connection pool (the scan refunds 4 due bounties on the same pool meanwhile). Scan: E2 (B3, `deadline == now` due, a later one not), E2 for `mode=ai` (no release), E3 (B6),
only `open` and `in_progress` scanned, a second run is a no-op, a locked row is skipped and refunded on the next run,
4 scans at once refund each bounty once, a failing bounty does not stop the others, a block of busy rows as large as
the batch does not hide the due bounties behind it. Scan tests run the fake clock 60
days in the past, so they never refund the live bounties other packages' tests create in the shared database.

FR-BT-3 tests: a take (exact row, event, outbox payload, no money moves), E49 with 100 racers (1 × 200, 99 ×
`BOUNTY_ALREADY_TAKEN`), E50 (19 vs 20, no row → 0, another domain does not count, poster-set 85), E51 (4th take
refused; `ai_precheck` does not count; 20 simultaneous takes by one taker → exactly 3), E59 (plus the DB check), E60
(and `kind=ai` on a human bounty), `excluded_taker_ids`, replay with and without Redis, every other status, 20 rounds
of take racing cancel (one winner each), 401/400/404, 12 takes on a 2-connection pool; `cmd/api` checks the real
`Taker` adapter and 12 takes on a 2-connection pool. Every refusal asserts that nothing was written.

FR-BT-2 tests: cancel of a human bounty (999/0 after 1000 → publish 100 → cancel; exact `bounty_events` row and
outbox payload), of an `ai` bounty (no `P-RELEASE`, `hold_state` stays `none`), replay with and without Redis, 409
from each of the 8 other states with nothing written, 403/404/401/400, 12 concurrent cancels (1 × 200 + 11 × 409,
and the same key from 12 goroutines: one execution), 12 cancels on a 2-connection pool, and every terminal rule
reachable before M7 (B3, B4, B6, B10 ×2, B12 ×2, B15, B17) driven through `Apply`: platform keeps exactly the fee,
frozen returns to 0, hold released, the postings replay as no-ops, no trigger leaves the terminal state.

Integration tests: `E1` (120 points for a 121 publish, a user with no account, exactly enough), `E45`, `E46` (both
bounds to the second), `E47` (20 OK, 21st 429 + `Retry-After`, 23:59:59 still the same day, next Beijing day resets,
30 concurrent → exactly 20), `E48` (8 racers for 121 points, 5 rounds → 1 × 201 + 7 × 409), idempotent replay with and
without Redis, `E34` folded claim, `mode=ai` accepted with E1 at reward + 1 (FR-BT-11), auth and field validation. Every refused publish asserts that no
bounty, event, outbox row or money movement was written; every test ends with the ledger invariants.

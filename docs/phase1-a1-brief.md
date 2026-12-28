# Phase 1 agent brief — A: ledger and bounty (milestone M1)

You are **agent a1** (role **A** in `AGENTS.md`). The contracts (OpenAPI, SQL migrations, event schemas, conventions, state machines, feature list) and the Phase 0 skeleton exist. **Your job is the M1 business logic: the points ledger and the bounty state machine.** This is money code: correctness, idempotency and concurrency matter more than speed. Do not edit contract files. If a contract is wrong or blocks you, append an entry to `docs/contract-issues.md` and work around it with a stub.

Read first: `AGENTS.md` (§0 priority order, §1 loop, §3 ownership, §6 definition of done, §8, §9, §10), `docs/conventions.md`, `docs/journal/README.md`, `db/schema-overview.md`, `events/README.md`, `docs/state-machines.md` (bounty machine B1–B17, postings `P-*`, invariants), and in `docs/spec/prd-v1.4.md`: 3.4, FR-AC-3 in 3.7, 5.1, 6, 8.1, 9, 13.3, 13.4. Also `docs/spec/milestone-plan.md` §3 (row M1) and §4 items 3 and 5; its header lists two rules that are stale. Where documents disagree, follow `AGENTS.md` §0; the contract files and CI-022 rank above PRD and plan text. One known case: the PRD E1 row in 11.1 says "balance below reward + 1", which is only the `mode=ai` case; B1 says `mode=human` needs `available ≥ reward + 1 + floor(reward×20/100)`.

## Update (owner, 2026-12-29, 2): before-and-after numbers are part of "done" (CI-O-006)
`docs/conventions.md` §15 and one new bullet in `AGENTS.md` §6: a PR that adds or changes an index, a query on a loaded route, a batch or a cache, or that says something got faster, carries before-and-after numbers in its description and in one file under `docs/perf/entries/`. You did this for migration 0012; the rule makes it standing and gives it one format. a3 builds `make perf-queries` and `make perf-compare`; until they are on main, measure as you did for 0012.
Small, with your next PR: (1) copy the 0012 measurement from `server/internal/bounty/README.md` into an entry (the template is in `docs/perf/README.md`; keep the day it was measured, 2026-12-26, and name the script). (2) Nothing to do for migration 0018: a3 measures it with the tool. (3) a3's PR will list what `platform/` would have to export for the fields that cannot be collected today (§15, "Not available"): wait for the owner's decision, do not build it ahead.

## Update (owner, 2026-12-29): CI-A-030, CI-D-016 (1) and CI-B-028 (3) are decided
One PR, first, because a3's dispatcher part and the second attempt of an AI bounty wait for item 1. Count it as one item that changes a state machine plus small items.
1. **The next verify attempt after B7 (CI-D-016 (1)).** `ApplyPrecheckResult` returns `NextVerifyAttempt int` in `PrecheckApplied`: for a `mode=ai` bounty returned by B7 it is the number of the next attempt (the incremented `pre_check_count` + 1), otherwise 0 (a human bounty; the third return, which is B8b). In `ai_result_job.go`, on the same transaction, call a hook when it is not 0: `NextVerify func(ctx, tx, bountyID string, attempt int, feedback []string) error` (a field that may be nil: nil logs and skips, as today). a3 implements the hook (it writes `ai.verify_requested` to the outbox and calls your `RecordVerifyTask`) in a file of its own and wires it; an error from the hook fails the transaction, so B7 and the next request happen together or not at all. Test with a fake hook: called once with the reasons of the event, not called on B8b or for a human bounty.
2. **CI-A-030.** (1) Clearing `ai_verify_task_id` when a result or a failure is applied is confirmed and in "AI bounties". (2) When a2's `claim.VerifyFacts` is on main, use it in `verifyClaims` and delete the temporary reads. (3) A `status=ok` result whose `process` does not fit the schema is B3b: refund on the same transaction (`reason=ai_failed`), not a permanent error.
3. **CI-B-028 (3).** Export a read-only `bounty.PartiesOf(ctx, q, bountyID)` in `api.go`: the poster, the taker (empty when none) and the claim, for a bounty in any state, no lock. Fill the optional `taker_id` of `bounty.status_changed` with the taker at the time of the event (the taker being removed by B8 is that taker); leave it out or null when there is none. Your tests that compare the whole payload change with it.
4. **`sources_dropped_total` (CI-C-018), in this same PR and before a3 sends it.** `processIn` in `bounty/verify.go` rejects unknown keys (`DisallowUnknownFields`), so the first result that carries the new key would be invalid and, by item 2 (3), refunded. Accept the optional `sources_dropped_total` (an integer, at least the length of the list, else invalid), store it and return it in `AiProcess`. a3 is told to send it only after this PR is on main.
Then back to your own three features (FR-BT-8, FR-BT-9, FR-AC-4).

## Update (owner, 2026-12-28, 6): CI-A-029 and CI-C-017 (5) are decided
Small items, with the PR of the update below (CI-A-028) or right after it.
1. `BountyDetail.my_favourite_id` is in the contract now (the owner's omission, CI-A-029 (1)): fill it as you described (a method on `Directory`, `claim.FavouriteID` in `cmd/api`); null for a guest and when not saved.
2. Migration 0018 adds `idx_arbitrations_requested_by`: no code changes; replace the plan in `arbitration/README.md` by the new one.
3. **Split the pending count** (CI-C-017 (5)): `PendingCount` returns two numbers, the cases where the caller is an arbitrator and those where the caller is a party (a user who is both in different cases counts in both; one case counts once, in the role the caller has in it). `UserMe.pending_as_arbitrator` and `pending_as_party` carry them and `pending_arbitrations` stays their sum. Tell a2 the new signature in your PR description: a2 changes the interface in `account/api.go` and its adapter; until then keep the old function working (add the new one beside it, and the owner deletes the old one's use with a2's PR).
4. CI-B-027: nothing for you. `bounty.ClaimIDsOf` from #214 is what a2 needed; a2 calls it. Its comment says "for module arbitration": make it say that module claim's adapter uses it too.

## Update (owner, 2026-12-28, 5): CI-A-028 is decided — the verify task is recorded on the bounty
One PR (it moves points: count it as such), before anything else, because a3's dispatcher and the end-to-end run wait for it.
1. **(1)(4)(6), the alternative, not your first option.** Migration 0017 adds `bounties.ai_verify_task_id` (partial unique index). Export `bounty.RecordVerifyTask(ctx, tx, bountyID, taskID)` for a3's dispatcher (called in the transaction that writes `ai.verify_requested`; each attempt overwrites). `ApplyVerifyResult` and the failure path find the bounty **by `task_id`**; a `task_id` that is not the bounty's current one is ignored, nothing written. Add `FailVerifyTask(ctx, tx, taskID, now)` for the `ai.task_failed` of a verify task. Stop writing `verify_task:<id>` into `bounty_events.note`; idempotency now rests on the column (after B2+B5 or a refund the same task finds a bounty that has left the state it applies to). The reason for the alternative: this path refunds and pays, so it accepts only the task dispatched for this bounty now.
2. **(2)** E51 is not applied to a `kind=ai` taker (state machines B2).
3. **(3)** UTrust AI is the user `0000000000000000000000YTA1` (migration 0017, `docs/conventions.md` §1). The caller passes it; keep `VerifyResult.AIUserID`. No unique index on `kind` yet: your tests and others create AI users with `testenv.NewUser(…, "ai")` (`docs/deferred.md` row 44). If your module needs a per-user row for it (an account), create it as you do for any user.
4. **(5)** A `status=ok` result with no item, or with an item that breaks the submission rules, is B3b: refund in the same transaction, `reason=ai_failed`.
5. **`GET /internal/ai/verify-input/{bounty_id}`** (`api/internal.openapi.yaml`, `VerifyInput`; CI-D-015 (1)(2)): yours, like the pre-check input; the claim's title, text and current `evidence_hash` through B's interface (ask a2 for a read-only function through a `CI-A-*` entry if none fits; until then use what `claim/api.go` exports today and say what is missing). `previous_items` = the items of the submission the pre-check returned last, empty on the first attempt. Any state; 404 for an unknown id.

## Update (owner, 2026-12-28, 3): CI-A-027 is decided; `listMyArbitrations`
CI-A-027: (2) `review.arbitration_status_changed` has an optional `arbitrator_ids` now: fill it when `to_status=awaiting_statements`; (4) confirmed and written into R2; (1)(3) are a2's (two read-only functions in `review/api.go`, `acceptedAt` on `ResumeObservation` and `FlipVerdict`): when they are on main, delete the adapter's SQL and pass the time through.
New, with the bounty half of FR-BT-11 or before it, as a small item: **`listMyArbitrations`** (`GET /api/v1/arbitrations?role=arbitrator|party`, `ArbitrationPage`; CI-B-025 (1)): the caller's cases, those with `pending=true` first, then newest first; a recused member sees the row. `pending` = an active arbitrator who has not voted in `deciding`, or a party who owes a statement or an answer to the open round. Give B a read-only function in `arbitration/api.go` that returns the caller's pending count, for `UserMe.pending_arbitrations` (B must not read your tables). Today an arbitrator can reach a case only by its URL: this operation is what fixes that until notifications exist. Also: fill `BountyDetail.my_favourite_id` with a2's `claim.FavouriteID` (CI-B-023 (5)).

## Update (owner, 2026-12-28, 2): FR-BT-11, the bounty module's half (after FR-RV-8)
Read "AI bounties" and rows B3b and B8b in `docs/state-machines.md` §1 and a3's brief (same date). After FR-RV-8, one PR: (1) `mode=ai` publishes are accepted (drop the `AI_UNAVAILABLE` refusal and its test); (2) a function in `bounty/api.go` that, for `ai.verify_completed` with `status=ok`, does B2 and B5 in one transaction as the AI user and stores `process` in `bounty_submissions.ai_process` (migration 0015; idempotent on `task_id`); (3) B3b and B8b (`P-REFUND`, `reason=ai_failed`), and the reconciliation knows them; (4) B7 on an AI bounty leaves it `in_progress` for a3's dispatcher to request the next attempt; (5) `getBounty` returns `Submission.ai_process`. a3 will propose the interface in a `CI-D-*` entry: answer it. The P2 items FR-BT-9, FR-BT-8 and FR-AC-4 come after this.

## Update (owner, 2026-12-28): CI-A-025 and CI-A-026 are decided, all as built
Both are confirmed and written into A3d, A4, A7 and A8 of `docs/state-machines.md`; nothing to change. The event field for notifying a replacement arbitrator waits for notifications (`docs/deferred.md` row 40). Your next batch: **FR-RV-8** (review-dissent arbitration: R1–R5, E63, E64 with R3d, the acceptance time passed to `ResumeObservation` and `FlipVerdict`, a2's three interface changes; a4's request button and case page are merged). Then one batch of the P2 items FR-BT-9, FR-BT-8 and FR-AC-4 (FR-AC-4 moves points: with it the batch is at most two items, so FR-BT-9 + FR-BT-8 first, FR-AC-4 after).

## Update (owner, 2026-12-27, 5): two features move to a3; E64 leaves FR-AR-4
NFR-EVT and NFR-PERF are a3's from now on (`docs/features.json` owner D): do not start them. If a3 needs something in `server/internal/platform/`, it asks through a `CI-D-*` entry and you build it in your next PR. E64 (R3d, the statement timeout of a review-dissent case) is no longer in FR-AR-4's `related_exceptions`; it stays with FR-RV-8, which needs B's `Reviews` interface. So FR-AR-4 is complete with E7, E8 and the deciding expiry for kind `bounty`: flip it when those pass (no `CI-A-025` needed for this; if you already opened it, the owner closes it with this text).
Your order: (1) the compensation split (migration 0013) with FR-AR-4 + FR-AR-3 if not yet in a PR; (2) FR-AR-6; (3) FR-RV-8 (with E64, the acceptance time for a2, and a2's three interface changes); (4) FR-BT-9, FR-BT-8, FR-AC-4 (P2).
Batch sizes changed (read `.claude/commands/next-feature.md` step 3): up to two items that move points, change a state machine or need a new table; up to three ordinary features; up to five small items; at most about 2 500 changed lines.

## Update (owner, 2026-12-27, 4): CI-A-024 is decided, option (a)
Migration 0013 adds `arbitrations.compensation_taker` and `arbitration_members.compensation` and drops `arbitrations.ruling` (also gone from `ArbitrationView`; the sqlc files of `arbitrationdb` are regenerated in the owner's PR). In your next PR, first: B14 writes both columns in its transaction (a recused member stays 0; the platform's part is the rest); `api.go` gives the reconcile job a read-only function on the caller's transaction; `bounty_unjudged` stops reporting B14, and a test proves a wrong split is reported. From CI-B-020 (6): pass the time the arbitration was accepted to `ResumeObservation` and `FlipVerdict` (with FR-RV-8). Then your batches go on: FR-AR-4 + FR-AR-3 (add B16 to the reconciliation), FR-AR-6, NFR-EVT + FR-RV-8.
From now on the owner starts your next batch as soon as your PR is merged, without waiting for the decisions on your open entries: go on with what you built and proposed; a decision that differs reaches you as an Update here, and you change it in your next PR. Stop and wait only for an entry you marked as blocking.

## Update (owner, 2026-12-27, 3): CI-A-023 is decided; FR-AR-5 comes next
New order of your batches: (1) **FR-AR-5** with the follow-ups of FR-AR-2 below, one PR; (2) FR-AR-4 + FR-AR-3; (3) FR-AR-6; (4) NFR-EVT + FR-RV-8. No path into `deciding` other than the test's ships before FR-AR-5.
Follow-ups of FR-AR-2 (CI-A-023): `getArbitration` returns `ArbMember.vote` and `reason`, null for every reader until the case is closed, then for the readers of the case; stop reading and writing `ruling` (it is deprecated and always null; the owner deletes it from the contract after your PR, `docs/deferred.md` row 38); write `arbitrator_ids` into `arbitration.status_changed` when `to_status=awaiting_statements`; FR-AR-5 removes the 409 on `taker` votes. The owner changed one assertion of `fr_ar_2_integration_test.go` in the contract PR (`"vote":` became `"vote":"`, because the generated `ArbMember` now always serialises `vote` and `reason`, as null until you fill them); strengthen it to check that both are null before closing. Flip FR-AR-2 in the same PR once a `taker` vote closes a case through B14 (its `test_pattern` no longer has `python`). (1) and (6) are confirmed as built.
a2's answer on the `Reviews` interface (journal entry `20261227-1100-b-content-arbitration-reviews-interface.md`): the names suit; three changes, all accepted: `DissentFacts` locks the panel row first and then the claim row with `FOR NO KEY UPDATE` (the order `voteReview` and the deadline scan use); `FlipVerdict(ctx, tx, panelID, now)` without a verdict argument (B reads `dissent_decision` itself); `PanelArbitrations` takes a querier (pool or transaction). After commit call `Reviews.Forget(ctx, claimID)`; map `claim.ErrVerdictConflict` to 409. Build this with FR-RV-8.

## Update (owner, 2026-12-27, 2): CI-A-022 is decided
(1) The `Tickets` interface stays as you built it and `cmd/api` keeps `arbitration.NoTickets{}`: the ticket write waits for the admin console (`docs/deferred.md` row 36), so do not wait for a2. (2) a2 answers your FR-RV-8 names in its next PR. (3) and (4) are confirmed as built and are now in `docs/state-machines.md` (B13; the note before §2.1). Go on with your batches: FR-AR-2 next, then FR-AR-4 + FR-AR-3.

## Update (owner, 2026-12-27): batches of up to three
`/next-feature` now takes a batch of up to three items and opens one pull request for it (read the changed `.claude/commands/next-feature.md` and AGENTS.md §2 rule 6): one item at a time inside the batch, each with its own commit, tests, evidence and journal entry. Your batches, in this order: **(1)** FR-AR-1 + FR-AR-2; **(2)** FR-AR-4 + FR-AR-3; **(3)** FR-AR-5 + FR-AR-6; **(4)** NFR-EVT + FR-RV-8 with the interface for a2 (CI-B-017 (5)), when a2's FR-RV-4 is on main (take NFR-EVT alone if it is not). A batch stays inside the arbitration module; money moves (FR-AR-5) are never squeezed: if batch (3) grows past the size limit, FR-AR-5 goes alone. FR-BT-10: the owner removed `python` and `ts` from its `test_pattern` (CI-A-020); a3 adds the page tests.

## Update (owner, 2026-12-26, late, 3): CI-A-021 is decided
Migration 0012 adds the two indexes you proposed (`idx_bounties_list_reward`, `idx_bounties_taker`); `idx_bounties_taker_active` stays. `LOGIN_REQUIRED` is in the contract for `mine`, as you built it. In your next PR, run the same EXPLAIN again for `sort=reward_desc` with `status=open` and for `mine=taken` without a status, and paste the two plans (before and after) into the PR and into the README of `bounty`: it is the evidence that the indexes are used.

## Update (owner, 2026-12-26, late, 2): the arbitration module serves B's review panels (CI-B-017 (5))
With FR-RV-8 in the M7 batch: the arbitration module's `api.go` gives B a read-only function that returns, for a list of panel ids, the arbitration id of each panel that has one (on the caller's transaction or pool, your choice; say which), and the check that R2 needs ("no arbitration for this panel yet"). Tell a2 the names in the PR; a2 wires `ReviewTask.arbitration_id` and the full R2 condition.

## Update (owner, 2026-12-26, late): CI-A-020 is decided; FR-BT-9 has a new rule (not for now)
CI-A-020: `docs/features.json` is edited as you proposed (30 finished entries; the owner's own count from the test files equals your list). Check after syncing that `make test-fr` passes for FR-BT-1, NFR-CONS and FR-PL-3 and say so in your next PR; for an unfinished feature, name in the delivering PR the languages that have no tests by design and the owner removes them. For your information only, nothing to build now: FR-BT-9 (P2) changed with CI-C-012 (3), see state machine B10 and row 30 of `docs/deferred.md`.

## Update (owner, 2026-12-26, night): `listBounties` gets `mine` as well (CI-O-004)
In the PR of the Update below (the read-only function, `mode`, `sort`), or in a small PR right after it if that one is already open: the optional parameter `mine` = `posted` (the caller is the poster) or `taken` (the caller is the taker). It needs a login: a guest who sends it gets 401 `UNAUTHORIZED`; without it the list stays public. It combines with `status`, `domain`, `mode` and `sort`, and `total` is that of the filtered list. Tests: each value, a guest, a user with no bounty of his own, and that another user's bounties never appear. Say which index each value uses (`idx_bounties_poster`, `idx_bounties_taker_active` covers only active states: say what a `taken` list of ended bounties costs and open a `CI-A-*` entry if an index is missing). a3's profile page waits for this.

## Update (owner, 2026-12-26, evening): two small things for B and C before M7 (CI-B-016, CI-C-011)
One PR, after the `test-fr` / `gen-sqlc` PR and before the M7 batch. a2 and a4 wait for it.
1. **`bounty/api.go`: a read-only function for the reputation consumer** (CI-B-016 (2), option (a)): for a bounty id it returns the taker and the claim id, reading on the caller's transaction (a `pgx.Tx` parameter), and an error a caller can test for when the bounty does not exist or has no taker. No table of yours is read by B. Name and exact signature are yours; write them in the README of `bounty` and tell a2 in the PR. Tests: a completed bounty, a bounty without a taker, a missing id.
2. **`listBounties`: `mode` and `sort`** (CI-C-011 (1)(2); the contract is merged): `mode` = `human` or `ai` filters; `sort` = `newest` (default: `created_at` descending, then `id` descending), `reward_desc` (reward descending, then newest), `deadline_asc` (deadline ascending, then `id`). `total` and the pages are those of the filtered list, with every combination of `status`, `domain`, `mode`. Say in the PR which index each order uses with `status=open` (EXPLAIN on a table of a few thousand rows) and whether one is missing: a missing index is a `CI-A-*` entry for the owner, not a migration of yours. An unknown value is 400 `VALIDATION_FAILED`.

## Update (owner, 2026-12-26, later): `make gen-sqlc`, and CI now checks sqlc output
Your question in #145 (the sandbox has no PyYAML, so `make gen` stops at its first step) is decided: the container stays as it is. In your next PR (the rule 3 one) add a target `gen-sqlc` to the `Makefile` that runs only `cd server && $(GO) run $(SQLC) generate`, with a `##` help line, and name it in the README of `server/internal/platform`. Agents run `make gen-sqlc` after every change to a query file; the two other generators read `api/openapi.yaml`, which only the owner changes, and the owner runs them. Since #146 the CI job `server` runs sqlc again and fails on any difference, so a generated file that was not written by sqlc no longer passes. Also remove the first block of `server/sqlc.yaml` (package `dbq`, queries `internal/platform/db/queries`) if nothing uses it: that directory does not exist and the block only leaves a stray `dbq` directory; say in the PR what you found.

## Update (owner, 2026-12-26): CI-A-018 and CI-A-019 decided; rule 3 is made more exact (CI-D-006 (3))
Before the M7 batch, small PRs in this order.
1. **Refused tips and the receiver check** (the CI-A-016 section below, plus CI-A-019 (2)): in the same PR the reconciliation checks the receiver of each tip against the evidence author, read through the `ledger.Evidences` interface on the job's transaction. Test: a `P-TIP` credited to another user than the author is reported as a difference.
2. **Rule 3** (the CI-A-017 section below): rule 3 of `events/README.md` is narrower since this PR. Only failing to **reach** the dependency is an infrastructure error (connection refused or reset, DNS, a timeout while connecting, shutdown, 502/503/504). A deadline that passes after the request was sent (a query that runs too long, `context.DeadlineExceeded` on a statement) **counts**. Build that distinction and test both sides of it; say in the README which pgx, go-redis and franz-go errors you put on the list. When this is merged and a3's half (#139, and its follow-up for the same narrowing) is on main, flip NFR-MQ.
3. **`make test-fr`** (CI-A-018): read the entry's `test_pattern` from `docs/features.json` for Go and Python; fail when a language that has a pattern for the feature matched no test (today Go prints `ok [no tests to run]`, pytest's exit code 5 is accepted, vitest runs with `--passWithNoTests`). A feature that has no tests in a language by design (its `test_pattern` has no entry for it) is not a failure. Show in the PR the output for `FR=NFR-CONS`, for `FR=FR-BT-1` and for an id that does not exist.
4. `docs/state-machines.md` §7 now says the reconciliation alerts and does not freeze until FR-AD-6 (CI-A-019 (1)): check that the README of `ledger` says the same and nothing more is needed in code.
5. **Generated code must be the generator's output** (found by the owner on 2026-12-26, do it in your first PR): `server/internal/ledger/ledgerdb/ledger.sql.go` on main is not what `make gen` (sqlc v1.27.0) writes from `queries/ledger.sql`. The generator gives `ReconcileIncomeTxnsRow.UserID string` and another order of the queries; main has `*string`, and `reconcile.go` lines 187 to 192 need the pointer, so the build breaks as soon as anyone regenerates. Change the query or the Go code so that the generated file is used unchanged (for example `COALESCE(MIN(a.owner_id), '')::text` and a check for the empty string, with a test; or a better way you find), run `make gen`, and show in the PR that `make gen` followed by `git diff --exit-code` prints nothing. Say in the PR how the file came to differ from the generator. Generated files are never edited by hand (AGENTS.md). After your PR the owner adds this check to CI for every sqlc package: today CI checks only `internal/platform/oapi` and `web/src/api/schema.d.ts`.

## Update (owner, 2026-12-25, later): CI-A-017 is decided — infrastructure errors are retried without limit
One small PR, after the NFR-CONS flip and before the M7 batch. Rule 3 of `events/README.md` is rewritten: three kinds of handler error. Build it in `platform/kafka`: one function that says whether an error is an infrastructure error (the closed list of rule 3; unwrap wrapped errors; pgx, go-redis, franz-go, net and context errors by type or code, never by matching message text where a type exists); such an error is not counted and is retried with backoff 1 s, 5 s, 30 s and then every 30 s, with one WARN line per minute; every other error counts as today; `Permanent` goes to the DLQ at once as today. Tests: the database is down for longer than 36 s (fake clock) and nothing is dead-lettered, then it comes back and every message is applied once and in order; an error that is not on the list is dead-lettered after 3 retries even while an infrastructure error happens in between (the counter is not reset by it); a handler that returns a wrapped connection error is recognised. Update the README of the package and remove "run `make dlq-replay` after an outage" where it no longer holds. The alert metric is row 24 of `docs/deferred.md`.

## Update (owner, 2026-12-25): CI-A-008 is closed — flip NFR-CONS
One small PR, right after the PR you are on. (3) "Consumption" in the invariant of `docs/state-machines.md` §7 is now defined (amounts that leave the user accounts for `platform_income`; movements between users are not consumption): make the reconcile check and its tests follow that sentence exactly, with one test per posting type that shows on which side of the rule it falls. (2) The reconcile job reads bounty data through a read-only function in `bounty/api.go` on the caller's transaction, composed in `cmd/worker`. a2's `TestNfrCons_*` test is on main (#127): check that `make test-fr FR=NFR-CONS` runs your tests and a2's, then flip NFR-CONS. That is the last P0 feature: say so in the PR title.

## Update (owner, 2026-12-25): CI-A-016 is decided — when a tip is refused
One small PR, before the M7 batch. (1), (2) and (3) are accepted as you built them; the key rule is in `docs/state-machines.md` §7 and `tips` is yours in `db/schema-overview.md`. (4): `tipEvidence` refuses a tip when the evidence is folded or its claim is folded (409 `CLAIM_FOLDED`), and when the author is banned or is an AI account (403 `FORBIDDEN`, `details.reason` = `author_not_tippable`). Read these facts through your `ledger.Evidences` interface on the request's transaction (extend it and the adapter in `cmd/api`), with the row locked so a fold between the check and the posting cannot slip through. No points move on a refusal; a test for each of the four cases and for the unchanged happy path.
## Update (owner, 2026-12-25): the M7 batch — arbitration (FR-AR-1 to FR-AR-6), FR-BT-10, NFR-EVT, then FR-RV-8
After the A part of NFR-MQ. Sources of truth, in this order: `docs/state-machines.md` §2 (A1–A8), §2.1 (R1–R5), §1 (B13–B16) and §7 (`P-MEDIATE`, `P-COMPENSATE`, `P-RELEASE`); `api/openapi.yaml` (`requestArbitration`, `getArbitration`, `submitStatement`, `respondMediation`, `voteArbitration`, `recuseArbitrator`, `requestReviewArbitration`); `events/` (`arbitration.*`, `review.arbitration_*`); PRD 3.5 and E6–E10, E63, E64. Package `server/internal/arbitration` (today only `doc.go` and `module.go`). One PR per row, in this order; each flips its feature only with `TestFR_AR_n` style tests green on CI.

| PR | Feature | What it covers |
|---|---|---|
| 1 | FR-BT-10 | `getBounty` already returns the poster view and the taker view. Check it against PRD 3.4 FR-BT-10 and the two prototypes (`docs/prototype/Detail.dc.html`, `DetailTaker.dc.html`), add `TestFR_BT_10` for what each role may and may not see, and list for a4 what the pages still lack. Small. |
| 2 | FR-AR-1 | B13 with A1 in one transaction: once per bounty (`ARBITRATION_ALREADY_REQUESTED`), only the taker of a rejected result, reward and hold stay frozen, no balance check on the poster. `getArbitration` for the parties and the arbitrators, nobody else. |
| 3 | FR-AR-2 | A2: three arbitrators, weighted random by open workload, eligibility and exclusions as the rule says; fewer than three eligible: stay `accepted` and alert (FR-AD-4 is postponed, so no admin assignment). A7: `voteArbitration`, signed reason, nobody sees another vote before casting their own, 2 of 3 closes. Outcome `poster` → B15 here; outcome `taker` → B14 in PR 6. |
| 4 | FR-AR-4 | `submitStatement` (A3) and the 48 h scans: A3d (a party without a statement loses, the case closes at once), deemed acceptance in mediation (A4), the `deciding` expiry (reassign non-voters and alert, never decide). Every scan is idempotent and safe to run twice at once (`FOR UPDATE SKIP LOCKED`), with a test that runs two scanners. |
| 5 | FR-AR-3 | `respondMediation`: A4, A5, A6 with ratios 70/60/50 from `config_params`; `P-MEDIATE` with the integer rounding of conventions §3 and `P-RELEASE` of the hold (B16). Property test: for any reward and round, taker part + poster part = frozen reward. |
| 6 | FR-AR-5 | Outcome `taker` (vote or default): B14, `P-SETTLE` and `P-COMPENSATE` from the hold (10 % taker, 3 % each arbitrator, the rest to the platform, amounts per conventions §3). Property test: the parts sum to the hold exactly; the ledger invariants hold after every outcome. A replayed close posts once. |
| 7 | FR-AR-6 | A8: `recuseArbitrator` with a reason, permanent for the case, a replacement is assigned under the same exclusions; a case never has two votes from one seat. |
| 8 | NFR-EVT | The telemetry path end to end: batch upload, validation against `events/schemas/telemetry.v1.json`, idempotent insert, daily partitions (creation ahead of time and a test at a day boundary). Independent of the rows above: do it whenever a row is blocked. |
| 9 | FR-RV-8 | Kind `review`, R2–R5. **Starts only after a2's review PRs 2 and 4 are merged** (panels with the dissent fields, the observation scan). No hold, no mediation, no points. |

**Data of module B, through an interface, as `bounty.Directory` does it** (`server/internal/bounty/api.go`, CI-040): declare the interface in `arbitration/api.go`, call it on the caller's transaction, and put a temporary read-only adapter in `cmd/api` and `cmd/worker` until B exposes its own.
- Eligibility for A2 and A8 (data in B's tables): the arbitrator switch, reputation in the claim's domain ≥ 80, at least 5 reviews, related accounts, conflicts. Open workload is your own table.
- For FR-RV-8: the facts R2 checks (the caller is `dissent_reviewer_id`, `dissent_until`, the panel is the claim's latest closed panel, the claim is `provisional`) and the three effects on the claim (C7 pause, C8 resume, C9 flip and resume). The effects are **writes to B's table, so B implements them** behind your interface and you call them in your transaction; you never update `claims` yourself. Agree the method names with a2 through a new `CI-A-*` entry that you open in your first PR of this batch (name it in the PR title); the owner answers it.

**For the owner's check on the host**: arbitration needs three eligible arbitrators. a2 builds a dev-only seed for eligible reviewers and arbitrators (its brief, PR 1); say in each PR which seeded users the owner signs in as and what to click. Pages for arbitration come from a4 after your PR 3 (`docs/prototype/Arbitration.dc.html`).

Stop and open a `CI-A-*` entry, for that row only, when a rule in the state machine and the OpenAPI disagree, or when a rule cannot be built without reading or writing a table of another module.

## Update (owner, 2026-12-24): three contract additions for the bounty pages; then integration fixes
One PR, before the per-user rate limit if that is not started yet, after it otherwise:
1. **Materials of a submission (CI-C-005 (1))**: `SubmissionEvidence.materials` (response only): for the poster and the taker, each key of `material_keys` comes back as a `MaterialRef` with a `download_url` valid for 15 minutes, in the same order; nobody else gets it. The presigner lives in another module: do not import it. Take a small interface in your module and let `cmd/api` pass the implementation in; if no suitable implementation is exported, file a CI-A entry and build the rest.
2. **`allowed_actions` (CI-A-012 (2))**: only what would succeed if the viewer called now (state, role, deadline, `due_at`), and nothing whose endpoint does not exist yet. A taker sees only its own submissions (CI-A-012 (1)).
3. **`Wallet.bounty_fees` (CI-C-004 (4))**: `getWallet` returns `publish_fee` and `compensation_percent` from `config_params`.
After that, integration starts on the owner's host: expect short fix requests that name a failing step; each is its own small PR.

## Update (owner, 2026-12-23, night): CI-A-013 is decided: migration 0007 is merged, finish FR-BT-5's Go half on it
One PR, before the rate limits:
1. **Task ownership (CI-A-013 (1))**: `bounty_submissions.precheck_task_id` exists now (unique when set). `RecordPrecheckTask` writes this column; drop the jsonb stand-in. An `ai.task_failed` whose task no submission holds stays a logged, skipped event.
2. **Submissions per taker (CI-A-013 (2))**: the unique key is `(bounty_id, taker_id, seq)`; `seq` is this taker's n-th submission. B8 also resets `submission_count` and `pre_check_count` to 0 (`docs/state-machines.md`). Tests: after three failed pre-checks and a reopen, a new taker can take the bounty and submit three times; the old taker stays excluded; `getBounty` shows each taker only its own submissions, and lists submissions by `created_at` (`seq` alone no longer orders them across takers).
3. **Pre-check timeout (CI-A-013 (3))**: a worker scan moves a bounty that entered `ai_precheck` more than `bounty.precheck_timeout_minutes` ago through B9b (`reason=precheck_skipped`). It must be safe against a result that arrives at the same moment (one of the two wins, the other is a no-op) and must not run twice for one bounty. Tests for both.
4. a2 is merging its summary handler into your `ai-result-handler` job (one reader for `ai.results`, a handler per event type). If its PR is merged before yours, merge main and keep that structure.
Then steps 3 and 4 of the Update below (the two rate limits). NFR-CONS: finish what its `verification` still needs after that.

## Update (owner, 2026-12-23, later): `getBounty` first; then the list below, with four small additions
New order. One PR each unless a line says otherwise.
1. **`getBounty` (your CI-A-011 (1)), now, before everything else.** The bounty detail page of the website and FR-BT-3 to FR-BT-7 need it against the real back end. Build it exactly as `api/openapi.yaml` describes it (fields by viewer, timeline, submissions); reuse the code that builds the detail at publish time. Tests: each viewer (poster, taker, other user, guest) sees only its fields.
2. The pre-check input API and the Go half of FR-BT-5 (the Update below, step 2). In the same PR: `location /internal/ { return 404; }` (CI-B-012 (2)); move `AI_SERVICE_TOKEN` into `config.Config` and refuse to start when it is set but shorter than 32 bytes (CI-B-012 (3); empty stays allowed and means every internal request is refused); add `YT_AI_CONTENT_BASE_URL` to `docker-compose.yml` and `.env.example` for ai-service (CI-D-003 (4)).
3. The per-IP zone and the per-user limit (the Update below, steps 3 and 4).
4. Small clean-ups, in any of the PRs above: delete `infra/ci/github-workflow-ci.yml` (CI-A-010); `server/sqlc.yaml` has a block that writes `internal/platform/db/dbq`, a package that is not in the repository (`make gen` leaves it behind as an untracked directory): remove the block and its empty query directory, or commit the package if something needs it, and say which in the PR.
CI-A-011 (2): keep the current domain filter for now. CI-A-011 (3) is done by a4.

## Update (owner, 2026-12-23): two small items from CI-C-004, in the PR of step 2 or a PR of their own before it
- **Mock payment page (CI-C-004 (1), closes CI-038 (1)).** Serve `GET /mock-gateway/topup/{order_id}` from the server, only when the environment is not production (fail closed: an unset or unknown environment counts as production). The page shows the order and one "pay" button; pressing it makes the server sign the callback with the gateway secret and call the existing `topupCallback` logic, so the browser never holds the secret. Tests: the route answers 404 in production mode; paying twice credits once.
- **`listBounties` (CI-C-004 (2)(5))**: order by `created_at` descending (then by `id` descending, so pages are stable); no `status` parameter means every status. Add tests for both.

## Update (owner, 2026-12-23): after NFR-SKEL: the pre-check input API, then rate limits (CI-D-001, CI-A-009)
Do not stop after NFR-SKEL any more. Next, in this order, one PR each:
1. **NFR-SKEL** (if not merged yet), as described below.
2. **Internal API for the AI pre-check, and the Go half of FR-BT-5.** `api/internal.openapi.yaml` is the contract: build `GET /internal/ai/precheck-input/{submission_id}` in the bounty module exactly as written there (read-only; `X-Internal-Token` = `AI_SERVICE_TOKEN`, constant-time compare, 401 when the variable is empty; the route is registered on the API server but is not under `/api/`). No code is generated from this file: write the response structs by hand and add a test that loads the YAML and checks that your JSON has exactly the required fields and no others. In `infra/nginx/nginx.conf` add `location /internal/ { return 404; }` with a `TestNfrGw_*` check, so the edge can never route it. Then finish what FR-BT-5 needs on the Go side (the state changes when the result of `ai.precheck_requested` arrives: `docs/state-machines.md`, PRD FR-BT-5, CI-D-001 (5)). FR-BT-5 is owned by D in `docs/features.json`: do not flip `passes`; say in the PR what a3 still has to do. If the state machine or the events leave something open, file a CI-A entry and build the part that is clear.
3. **Coarse per-IP limit at the edge** (CI-A-009 (2a)): a new Nginx zone for all requests keyed on the client address, rate = `ratelimit.ip_per_minute` (1200, migration 0005), on top of the existing zones; extend `TestNfrGw_*` (the number must equal the seed).
4. **Per-user limit in the server** (CI-A-009 (2b)): a middleware after authentication that reads `ratelimit.user_per_minute` and limits each user id on Redis. Use one atomic Redis operation (a Lua script or an equivalent single command sequence that cannot race), return 429 in the standard error body with `Retry-After`, and decide and document what happens when Redis is down (the rule of `docs/conventions.md` for Redis outages applies; if it does not cover this case, file a CI-A entry). Tests: two users do not share a bucket; the limit holds under concurrent requests; a forged `Authorization` header does not skip the edge limit of step 3.

Postponed (owner, 2026-12-23, `docs/deferred.md` row 13): the admin console FR-AD-1 to FR-AD-10 and reports and penalties FR-MD-1 to FR-MD-6. Do not pick them, even when they are the next `passes: false` entry of your owner letter. Review (FR-RV) and arbitration (FR-AR) stay.

## Update (owner, 2026-12-22): your M1 list is finished; next are NFR-GW, then NFR-SKEL
Every feature in the table below is merged. NFR-CONS stays `passes: false` until a2 adds a `TestNfrCons_*` test (CI-A-008 (1)); do not flip it before that.

Next, in this order, one PR each:
1. **NFR-GW** (M0, P0): Nginx reverse proxy, static files, rate limit with 429, HTTPS termination. `infra/nginx/nginx.conf` and `infra/nginx/gen-cert.sh` exist from phase 0: read PRD section 9 (gateway) and find what is still missing. Docker is blocked for you, so write tests that run without it (for example parse the config and check the rate-limit zone, the 429 status, the TLS directives and the upstreams), named `TestNfrGw...`. The real run is the `compose-smoke` job. You may not edit `.github/`; if the smoke job needs a new check, file `CI-A-009`.
2. **NFR-SKEL** (M0, P0): same method. Write `TestNfrSkel...` for what can be checked without Docker (the compose file is consistent, every service has a health check), and list in the PR what only `compose-smoke` proves. Flip `passes` only when the rule in `docs/features.json` (`rules`) and `AGENTS.md` allows it.

Stop after NFR-SKEL. The next batch (M5: FR-CL-6, FR-AD-6, the A part of NFR-MQ; then M7) comes in a later Update.

## Update (owner, 2026-12-22): CI-A-006 is decided

- `ClaimBountyIDs` lists every bounty that has not ended, plus those that ended in the last 30 days, newest first, at most 50. Make this its own small PR after your current one.
- CI now runs the integration tests (`go test -tags integration -p 1 ./...`).

## Update (owner, 2026-12-22): CI-A-005 and CI-B-004 (2)
After FR-BT-7, add in a separate PR a read-only function in `bounty/api.go` (on the caller's transaction) listing one claim's `open` bounty ids and those ended in the last 30 days. AI pre-check `reasons` may quote submission text: treat them as plain text.

## Update (owner, 2026-12-22): CI-A-004 is decided
See `docs/contract-issues.md`. Nothing changes in your current feature.

## Update (owner, 2026-12-21, after PR #29): CI-A-002 and CI-A-003 are decided; next is FR-BT-4

This section overrides the older text below. Items 1 and 2 of the previous update (shared auth middleware, FR-BT-3 follow-up) are done and merged (#27, #29).

- **CI-A-002 (`decided`):** your implementation stands. `adminMe` gets its 403 at M7; do nothing now. No admin role table in Phase 1. Only `banned` is refused; login-only reads do not check bans.
- **CI-A-003 (`decided`):** `BOUNTY_DEADLINE_PASSED` is "该悬赏已过截止时间"; FR-BT-4 uses the same text.
- **Next:** FR-BT-4, then FR-BT-6, then FR-BT-7, one PR each. New entries are `CI-A-004` onwards.
- **CI does not run integration tests.** The `server` job runs `go test ./...` without `-tags integration`, so green checks say nothing about them. Before you open a PR, after merging `main`, run `cd server && go vet -tags integration ./... && go test -tags integration -run 'Integration|FR_' ./...` and put the result in your report.

## Update (owner, 2026-12-21): decisions on your contract issues, and the shared auth middleware comes first

`main` has your FR-AC-3, FR-BT-1, FR-BT-2 and FR-BT-3 PRs. The owner decisions on CI-040, CI-041, CI-042, CI-045 and CI-A-001 are in `docs/contract-issues.md` (status `decided`) and in the contract files. Where this section and the text below disagree, this section wins.

**Your next PRs, one after the other (`AGENTS.md` §1), then FR-BT-4, FR-BT-6 and FR-BT-7 as before:**

1. **Shared auth middleware** in `server/internal/platform/auth` (agent b waits for it; CI-044, CI-B-001, `docs/conventions.md` §7).
   - `Optional(v)`: no `Authorization` header means guest (no principal in the context); a valid access token puts the principal in the context; a header that is present but invalid, expired, revoked or of the wrong kind (a refresh token as an access token) answers 401 `UNAUTHENTICATED`, never a silent guest. Your own `listBounties` (guest-callable) uses it later.
   - `RequireActive`: for write operations. A banned user (`users.status='banned'`, read from the database on every call) gets 403 `ACCOUNT_BANNED`. It reads the status through a small interface declared in `platform/auth`, with a temporary read-only SQL adapter in `cmd/api` (modules never read each other's tables; same pattern as your `Directory`). Not on `logout`, `createAppeal`, `contactModerators`.
   - Wire it on every write route that exists today (top-up, `createBounty`, `takeBounty`, `cancelBounty`, ...) and make it easy for agent b to use without touching `platform/`. Without a token a user route answers 401 `LOGIN_REQUIRED`, an admin route 401 `UNAUTHENTICATED`, a logged-in non-admin on an admin route 403.
   - Tests: guest, valid, expired, forged, revoked, refresh token used as an access token, banned, no token on an admin route, and one banned-user case per write route.
2. **FR-BT-3 follow-up** (CI-A-001). Start it after the owner says the contract PR of 2026-12-21 is merged (you need the new `TAKER_EXCLUDED` code and the regenerated types): E51 counts every unfinished bounty of the taker (`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`, `arbitrating`); a second take by an excluded taker returns 403 `TAKER_EXCLUDED`; `now < deadline` guard and 409 `BOUNTY_DEADLINE_PASSED`; `kind=ai` skips E50 only; the AI taking a human bounty keeps 403 `FORBIDDEN`. Check order: status → deadline → E59 → E60 → excluded → E50 → E51. Update the tests, including the E51 test that today shows a take after `ai_precheck`.

Other decisions that touch your work: CI-041 (PostgreSQL counting, business day Asia/Shanghai: nothing to change if it works as you described), CI-042 (nothing to build now; `telemetry-bridge` is yours later, P1), CI-045 (B17 `force_complete` only with a taker, which your `Apply` already enforces; a cancel after the deadline stays B4), CI-040 (`sqlDirectory` stays until the owner tells you that B's read functions exist). Your new entries are `CI-A-002` onwards.

## Your features (`docs/features.json`, owner A, milestone M1)

| FR / NFR | What | E numbers listed in `features.json` |
|---|---|---|
| FR-AC-3 | simulated top-up and wallet: `createTopup`, `getTopup`, `topupCallback`, `getWallet`, `listLedger` (`P-TOPUP`). **The ledger core ships in this PR** | E42, E43, E44 |
| FR-BT-1 | publish, B1 (`createBounty`, `P-PUBLISH`) | E1, E45, E46, E47, E48 |
| FR-BT-2 | the 1-point fee is never refunded; cancel, B4 (`cancelBounty`) | E2 |
| FR-BT-3 | take, B2 (`takeBounty`) | E49, E50, E51, E59, E60 |
| FR-BT-4 | submit evidence, B5 (`submitBountyEvidence`); expiry, B3 and B6 (worker scan) | E2, E3, E52, E53 |
| FR-BT-6 | accept B10 / reject B11 (`acceptBountyResult`, `rejectBountyResult`), 48 h auto-accept | E55 |
| FR-BT-7 | accept the rejection, B12 (`acceptRejection`), 48 h no-reply refund | none |
| NFR-CONC, NFR-CONS | concurrency and consistency suites | none |

Postings you implement: `P-TOPUP`, `P-PUBLISH`, `P-SETTLE`, `P-REFUND`, `P-RELEASE`.

**What the E numbers added to your features mean.** All of them are in `related_exceptions` now, so a feature's `passes` only flips when its E tests are green. Write one E-numbered test for each: E44 (top-up page closed, order stays pending, a late callback credits once), E45 (reward not an integer or outside 10–10000), E46 (deadline outside 24 h to 30 days), E47 (21st publish of the day returns 429), E48 (two publishes race for a balance that covers one), E51 (taker already has 3 in progress), E52 (bounty evidence path: no source and no material, or more than 10 items; it is also listed under FR-CL-5, owner B, which owns the claim-evidence path), E55 (accept races the 48 h auto-accept).

## Out of scope (do not build)

- AI pre-check outcomes B7, B8, B9, B9b and E4, E54, E61: FR-BT-5 is M3 (owner D). Because B5 leaves a bounty in `ai_precheck`, you may add the pure domain transition functions for B7–B9b (same locking code, unit tests only). Do not write the `ai.precheck.completed` consumer and do not flip FR-BT-5. Until M3, tests drive those transitions by calling the domain function.
- `mode=ai` publishing returns `AI_UNAVAILABLE` (`docs/features.json` rule 5).
- Arbitration, mediation, compensation payout, force end: B13–B17, `P-MEDIATE`, `P-COMPENSATE`, `requestArbitration` (M7). Do not register `requestArbitration`.
- Reconcile job and admin endpoints (`adminReconcile`, `adminAdjust`), `P-TIP`, `P-SHOP`, `P-ADJUST`, `rateBounty`, and the rest of M5 messaging (dead-letter queue, offsets). The Kafka relay and the ai-task-dispatcher are agent D's (a3) since 2026-12-22, not yours. You write outbox rows in the same transaction as the state change; you do not publish them.

## How to build it

- **Order of PRs** (one feature per PR, `AGENTS.md` §1): FR-AC-3 (with the ledger core, `platform/idempotency` and the write side of `platform/outbox`) → FR-BT-1 → FR-BT-2 → FR-BT-3 → FR-BT-4 → FR-BT-6 → FR-BT-7 → NFR-CONC and NFR-CONS. After each PR, send the final report and **stop**. Continue only when the owner says the PR is merged; then reset your branch to `origin/main`.
- Points are integers. `floor(reward×20/100)` is integer arithmetic. No floating point anywhere in money code.
- Every business operation is **one database transaction**: idempotency key (the posting keys in `docs/state-machines.md`, for example `bounty:{id}:publish`; the HTTP `idempotency-key` for B1), a conditional state change guarded by the current state or version (the loser gets the 409 named in the table), account rows locked in ascending id order, balanced entries (debits equal credits), and the event row in the outbox, all committed together or not at all.
- Time comes from `platform/clock` (injectable), never `time.Now()` in domain code. Expiry and the 48 h timeouts are scans in `server/cmd/worker/` using `FOR UPDATE SKIP LOCKED`; running a scan twice changes nothing. Put your code in your own files (for example `server/cmd/worker/bounty_jobs.go`) and keep your edit to `main.go` to one registration line. B also registers jobs in the worker; whoever merges second rebases.
- Cross-module data (for example the domain reputation behind E50): do not import another module. Go through an interface in `internal/bounty/api.go`. If the contracts do not say how to get the data, record it in `docs/contract-issues.md` and use a stub.
- You need a new dependency: stop that feature and report module and version (`AGENTS.md` §4). The owner adds it to the offline cache.
- Push your branch `agent/a-ledger`; the owner opens the PR in the browser (you cannot use `gh`).

## Tests (what "done" means)

- Name tests after `test_pattern` in `docs/features.json` (Go: `TestFR_BT_1_…`) and write one E-numbered test for every E number above (naming rule: `AGENTS.md` §6 and `docs/conventions.md`). `make test-fr FR=FR-BT-1` must run and pass them.
- Unit: a **table-driven test over the whole bounty transition table**: every state × trigger, legal pairs succeed, all other pairs are rejected and change nothing.
- Integration (`-tags integration`, names matching `Integration|FR_`): run against your own namespace on the host middleware, using the `YT_*` variables of your sandbox. List the names only (`env | cut -d= -f1 | grep '^YT_'`), never print values. You cannot run Docker or Testcontainers.
- Negative tests are required: illegal transition, replay of the same idempotency key, concurrent winners.

## Acceptance (all must be true; paste the evidence into your journal entry)

| Check | How |
|---|---|
| 100 concurrent `takeBounty` calls: exactly 1 success, 99 × 409 `BOUNTY_ALREADY_TAKEN` | NFR-CONC integration test |
| After the concurrency suite: Σ over all accounts = 0; every `txn_id` debits = credits; `Σ user.frozen = Σ non-terminal (reward + hold)` | NFR-CONS test running the invariant SQL |
| Duplicate and late top-up callbacks credit once (E43) | integration test |
| Every `P-*` posting replayed with the same key changes no balance | one test per posting |
| Every terminal state reached in tests: no fee refund, and for `mode=human` no hold left over | FR-BT-2 test; `ck_bounties_hold_terminal` |
| 48 h boundary: accept racing the auto-accept, one wins and the other gets 409 (E55) | test with a fake clock |
| A caller who is not a party to the bounty gets 403 on every bounty endpoint | one test per endpoint |
| `make lint`, `make lint-deps`, `make test`, `make test-int`, `make contract-check` green | local run, then CI |
| `make smoke` needs Docker: you cannot run it; the owner runs it on the host after merge | say so in the report |
| Nothing changed under `api/`, `db/migrations/`, `events/`, `docs/state-machines.md`, `docs/conventions.md`; in `docs/features.json` only `passes` and `evidence` of the finished feature | `git diff --stat origin/main -- <paths>` |

When a feature's tests are green, set `passes: true` and fill `evidence` = `{"commit": <sha of the commit that adds the code and tests>, "tests": [names], "journal": <entry file>}` in the last commit of the PR. That is the only change you may make to `docs/features.json`. Write a journal entry whenever `docs/journal/README.md` asks for one.

## Do not

- Do not edit contract files, other agents' directories (B: `account`, `claim`, `vote`, `lookup`; D: `ai-service/`), `.devcontainer/`, `.claude/`, `.github/` (`AGENTS.md` §10).
- Do not add dependencies beyond `AGENTS.md` §4, do not commit secrets, `.env` or `agent.env`, do not print environment values.
- Do not try to run Docker or `sudo`; both are blocked on purpose.
- Do not skip a failing check by weakening it. If something cannot be made to work, stub it, write the journal entry, and list it under "Not done" in the report.

## Final report to the owner (bilingual, Chinese first, `AGENTS.md` §9)

The same text goes into the PR description (`.github/pull_request_template.md`). Say what runs, what is stubbed, what you appended to `docs/contract-issues.md`, the test names and results per E number, the branch and the commit SHA. If something must run on the host (`make smoke`, anything that needs Docker), end with numbered steps and the expected output.

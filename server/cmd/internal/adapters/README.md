# cmd/internal/adapters — read-only adapters between modules (agent A)

Temporary adapters that give modules `ledger` and `arbitration` (A) data that module B stores, shared by `cmd/api` and
`cmd/worker` (Go `internal`: only packages under `cmd/` can import them). They live in the composition root so no
module reads another module's tables (AGENTS.md §3; the same pattern as `sqlDirectory`, CI-040). Each is replaced by a
function of B's `api.go` once B exports one.

| Type | Implements | Used by | Reads |
|---|---|---|---|
| `BountyTakers` (agent B) | `account.BountyTakers` | the `reputation-bounty` consumer (`cmd/worker/reputation_bounty_job.go`) | `bounty.TakerOf` (module bounty's function) and `claim.Directory` (module claim's), no table of its own |
| `Evidences` | `ledger.Evidences` | `tipEvidence` (`cmd/api`), the daily reconciliation (`cmd/worker/reconcile`) | `evidences`, `claims`, `users` |
| `ArbitrationBounties` | `arbitration.Bounties` | `requestArbitration`, `getArbitration`, `voteArbitration` (`cmd/api`), the A2 scan (`cmd/worker`) | nothing of B: it adapts module bounty's `ArbitrationSide` (both modules are A's) |
| `Arbitrators` | `arbitration.Arbitrators` | the A2 scan (`cmd/worker`), the FR-AR-2 tests (`cmd/api`) | `users`, `user_domain_reputation`, `review_votes`, `claims` |
| `AIUserID` (agent D, constant, `ai_user.go`) | — | the verify part of `ai-result-handler` (`cmd/worker/ai_result_verify.go`, FR-BT-11) | nothing: UTrust AI's fixed id `0000000000000000000000YTA1` (migration 0017, conventions §1), passed to `bounty.VerifyResult.AIUserID` |
| `Reviews` | `arbitration.Reviews` | `requestReviewArbitration`, `getArbitration`, `voteArbitration`, `submitStatement`, `recuseArbitrator` (`cmd/api`), the A2 and due scans (`cmd/worker`) (FR-RV-8) | the writes and `DissentFacts` are module B's `review.ArbitrationSide`; `LatestClosedPanel` (`claims`, `review_panels`) and `Panel` (`review_panels`, `review_votes`, `claims`) are read-only SQL here until B exports them (CI-A-027 (1)); B's errors are mapped to `arbitration.Err*`; the acceptance time is dropped until B's `ResumeObservation` and `FlipVerdict` take it (CI-A-027 (3)) |

`Evidences.ForTip` returns the author and the four refusal facts of CI-A-016 (4) (evidence folded, claim folded,
author banned, author is an AI account) and locks the claim, evidence and author rows `FOR SHARE` until the caller's
transaction ends, so a fold or ban cannot commit between the check and the posting. **Lock order: claim → evidence →
user** (parent first, one statement each): a fold written by B must lock in the same order (claim, then its
evidences), or it can deadlock with a tip. `Evidences.Authors` maps evidence
ids to authors for the receiver check of the reconciliation (CI-A-019 (2)); no lock. Both run on the caller's
transaction, never on a second pool connection (AGENTS.md §8).

Tests: `TestFR_CL_6_AdapterEvidences_Integration` and `TestFR_CL_6_TipProductionWiring_Integration` (`cmd/api`),
`TestNfrCons_ReconcileTipReceiver_Integration` (`cmd/worker`).

`Arbitrators.Eligible` (FR-AR-2, A2) returns, ascending, the human accounts with status `normal`, both switches on,
reputation ≥ `MinReputation` in the claim's domain and ≥ `MinReviews` votes cast on closed review panels, minus
`Exclude`; no lock, on the caller's transaction. Test: `TestFR_AR_2_Eligibility_Integration` (`cmd/api`), one user per
rule that fails it. `ArbitrationBounties` moved here from `cmd/api/arbitration.go` because the worker's A2 scan needs
it too.

`BountyTakers.AcceptedTaker` (CI-B-016 (2)) composes two exported functions, so it reads no other module's table
itself: the taker and the claim id from `bounty.TakerOf`, the claim's domain from `claim.Directory.Claim` (which locks
the claim row `FOR SHARE`; the reputation transaction never updates `claims`). Unknown bounty →
`account.ErrBountyNotFound`; no taker → `""`. Tests: `TestFR_RV_7_BountyTakersAdapter_Integration`,
`TestFR_RV_7_BountyAccepted*_Integration` (`cmd/worker`).

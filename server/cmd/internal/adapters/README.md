# cmd/internal/adapters — read-only adapters between modules (agent A)

Temporary adapters that give module `ledger` (A) data that module `claim` (B) stores, shared by `cmd/api` and
`cmd/worker` (Go `internal`: only packages under `cmd/` can import them). They live in the composition root so no
module reads another module's tables (AGENTS.md §3; the same pattern as `sqlDirectory`, CI-040). Each is replaced by a
function of B's `api.go` once B exports one.

| Type | Implements | Used by | Reads |
|---|---|---|---|
| `BountyTakers` (agent B) | `account.BountyTakers` | the `reputation-bounty` consumer (`cmd/worker/reputation_bounty_job.go`) | `bounty.TakerOf` (module bounty's function) and `claim.Directory` (module claim's), no table of its own |
| `Evidences` | `ledger.Evidences` | `tipEvidence` (`cmd/api`), the daily reconciliation (`cmd/worker/reconcile`) | `evidences`, `claims`, `users` |

`Evidences.ForTip` returns the author and the four refusal facts of CI-A-016 (4) (evidence folded, claim folded,
author banned, author is an AI account) and locks the claim, evidence and author rows `FOR SHARE` until the caller's
transaction ends, so a fold or ban cannot commit between the check and the posting. **Lock order: claim → evidence →
user** (parent first, one statement each): a fold written by B must lock in the same order (claim, then its
evidences), or it can deadlock with a tip. `Evidences.Authors` maps evidence
ids to authors for the receiver check of the reconciliation (CI-A-019 (2)); no lock. Both run on the caller's
transaction, never on a second pool connection (AGENTS.md §8).

Tests: `TestFR_CL_6_AdapterEvidences_Integration` and `TestFR_CL_6_TipProductionWiring_Integration` (`cmd/api`),
`TestNfrCons_ReconcileTipReceiver_Integration` (`cmd/worker`).

`BountyTakers.AcceptedTaker` (CI-B-016 (2)) composes two exported functions, so it reads no other module's table
itself: the taker and the claim id from `bounty.TakerOf`, the claim's domain from `claim.Directory.Claim` (which locks
the claim row `FOR SHARE`; the reputation transaction never updates `claims`). Unknown bounty →
`account.ErrBountyNotFound`; no taker → `""`. Tests: `TestFR_RV_7_BountyTakersAdapter_Integration`,
`TestFR_RV_7_BountyAccepted*_Integration` (`cmd/worker`).

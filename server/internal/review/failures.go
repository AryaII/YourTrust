package review

import (
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// Machine labels of state_transition_failures_total for this module (docs/conventions.md §8, CI-A-033). Both
// machines are a2's; every label value is a state name from a CHECK constraint, a closed set.
const (
	// MachineClaim is the claim verdict state, claims.verdict_state (docs/state-machines.md §3).
	MachineClaim = "claim"
	// MachineReview is the review task, review_votes.status: assigned → voted (the vote) or recused (the deadline).
	MachineReview = "review"
)

// refuse counts a refused transition of machine from state from to state to and returns err, which must answer
// 409 ILLEGAL_STATE_TRANSITION. Counted where the refusal is a wrong state with one target: a vote on a recused task
// (review, recused → voted), a third vote whose claim is not in_review (claim, → provisional or no_verdict, the
// outcome already decided), C7/C8/C9 on a claim that is not provisional (claim, → provisional). Not counted (§8):
// 0 rows under the lock (VERSION_CONFLICT in all but name), a second vote on a voted task (already done), and C9 on a
// panel that is not the claim's newest closed one or has no dissenter (not a wrong claim state).
func refuse(machine, from, to string, err error) error {
	metrics.StateTransitionFailure(machine, from, to)
	return err
}

// refuseClaim is refuse on the claim machine with claim.ErrVerdictConflict (409 through module arbitration).
func refuseClaim(from, to string) error {
	return refuse(MachineClaim, from, to, claim.ErrVerdictConflict)
}

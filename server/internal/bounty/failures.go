package bounty

import (
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// Machine is the machine label of state_transition_failures_total for this module (platform/metrics, CI-O-010).
const Machine = "bounty"

// noState is the from label of a transition asked before the bounty exists (StatusNone), and the to label of a
// trigger without a single target (none today; TestStateTransitionFailure_TargetsAreUnique keeps it so).
const noState = "none"

// triggerTarget maps every trigger to the state its rules lead to. Every trigger has exactly one target in the table
// (B3/B6 and B3b/B8b share theirs), so a refused transition can name where it was going without a rule.
var triggerTarget = func() map[Trigger]Status {
	m := map[Trigger]Status{}
	multi := map[Trigger]bool{}
	for _, r := range Rules {
		if to, ok := m[r.Trigger]; ok && to != r.To {
			multi[r.Trigger] = true
		}
		m[r.Trigger] = r.To
	}
	for t := range multi {
		delete(m, t)
	}
	return m
}()

func stateLabel(s Status) string {
	if s == StatusNone {
		return noState
	}
	return string(s)
}

// refuse counts the refusal of trigger t from state from in state_transition_failures_total{machine="bounty"} and
// returns err, which must be a 409 ILLEGAL_STATE_TRANSITION. Every place of this module that refuses a transition of
// the machine with that code returns through refuse (or illegal); the ratings' 409s are not transitions and are not
// counted. Both labels are state names, a closed set.
func refuse(from Status, t Trigger, err error) error {
	metrics.StateTransitionFailure(Machine, stateLabel(from), stateLabel(triggerTarget[t]))
	return err
}

// illegal is refuse with the generic 409 ILLEGAL_STATE_TRANSITION.
func illegal(from Status, t Trigger) error { return refuse(from, t, yterr.ErrIllegalState) }

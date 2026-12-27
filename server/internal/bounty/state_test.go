package bounty

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// expected is the transition table written out independently of Rules: from → trigger → to.
var expected = map[Status]map[Trigger]Status{
	StatusNone: {TrigPublish: StatusOpen},
	StatusOpen: {
		TrigTake: StatusInProgress, TrigDeadlinePassed: StatusRefunded, TrigCancel: StatusCancelled,
		TrigAIFailed:    StatusRefunded,
		TrigForceRefund: StatusRefunded, TrigForceComplete: StatusCompleted,
	},
	StatusInProgress: {
		TrigSubmit: StatusAIPrecheck, TrigDeadlinePassed: StatusRefunded, TrigAIFailed: StatusRefunded,
		TrigForceRefund: StatusRefunded, TrigForceComplete: StatusCompleted,
	},
	StatusAIPrecheck: {
		TrigPrecheckFailed: StatusInProgress, TrigPrecheckFailedFinal: StatusOpen,
		TrigPrecheckPassed: StatusPendingAcceptance, TrigPrecheckSkipped: StatusPendingAcceptance,
		TrigAIFailed:    StatusRefunded,
		TrigForceRefund: StatusRefunded, TrigForceComplete: StatusCompleted,
	},
	StatusPendingAcceptance: {
		TrigAccept: StatusCompleted, TrigAutoAccept: StatusCompleted, TrigReject: StatusRejected,
		TrigForceRefund: StatusRefunded, TrigForceComplete: StatusCompleted,
	},
	StatusRejected: {
		TrigAcceptResult: StatusRefunded, TrigAutoAcceptResult: StatusRefunded,
		TrigRequestArbitration: StatusArbitrating,
		TrigForceRefund:        StatusRefunded, TrigForceComplete: StatusCompleted,
	},
	StatusArbitrating: {
		TrigArbitratedTaker: StatusCompleted, TrigArbitratedPoster: StatusRefunded, TrigMediated: StatusCompleted,
	},
}

// TestFR_BT_1_TransitionTable checks every (state, trigger) pair, legal and illegal, against docs/state-machines.md §1.
func TestFR_BT_1_TransitionTable(t *testing.T) {
	states := append([]Status{StatusNone}, AllStatuses...)
	legal := 0
	for _, s := range states {
		for _, tr := range AllTriggers {
			want, ok := expected[s][tr]
			r, got := Lookup(s, tr)
			if !ok {
				assert.Falsef(t, got, "%q --%s--> must be illegal (409 ILLEGAL_STATE_TRANSITION)", s, tr)
				continue
			}
			legal++
			if assert.Truef(t, got, "%q --%s--> must be legal", s, tr) {
				assert.Equalf(t, want, r.To, "%q --%s-->", s, tr)
			}
		}
	}
	assert.Equal(t, len(Rules), legal, "every rule is reachable and no rule is duplicated")
}

func TestFR_BT_1_TerminalStatesHaveNoExit(t *testing.T) {
	for _, s := range AllStatuses {
		for _, tr := range AllTriggers {
			if _, ok := Lookup(s, tr); ok {
				assert.Falsef(t, s.Terminal(), "terminal %q has an exit via %s", s, tr)
			}
		}
	}
}

// Every rule into a terminal state must free or consume the compensation hold (rule 6, ck_bounties_hold_terminal).
func TestFR_BT_1_TerminalTransitionsSettleTheHold(t *testing.T) {
	for _, r := range Rules {
		hasHoldPosting := false
		for _, p := range r.Postings {
			if p == PRelease || p == PCompensate {
				hasHoldPosting = true
			}
		}
		assert.Equalf(t, r.To.Terminal(), hasHoldPosting, "%s %q --%s-->", r.ID, r.From, r.Trigger)
	}
}

func TestFR_BT_1_ReasonCodesMatchContract(t *testing.T) {
	want := []string{
		"published", "taken", "no_taker", "deadline_missed", "cancelled", "submitted", "precheck_failed", "reopened",
		"precheck_passed", "precheck_skipped", "accepted", "auto_accepted", "rejected", "result_accepted",
		"auto_result_accepted", "arbitration_requested", "arbitrated", "mediated", "forced", "ai_failed",
	}
	seen := map[string]bool{}
	for _, r := range Rules {
		seen[r.Reason] = true
	}
	got := make([]string, 0, len(seen))
	for k := range seen {
		got = append(got, k)
	}
	assert.ElementsMatch(t, want, got)
}

func TestFR_BT_1_PublishRule(t *testing.T) {
	r, ok := Lookup(StatusNone, TrigPublish)
	require.True(t, ok)
	assert.Equal(t, "B1", r.ID)
	assert.Equal(t, ActorUser, r.Actor)
	assert.Equal(t, []Posting{PPublish}, r.Postings)
	assert.Equal(t, "published", r.Reason)
}

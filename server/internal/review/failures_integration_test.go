//go:build integration

package review

// state_transition_failures_total for the claim and review machines (CI-A-033, docs/conventions.md §8). The registry
// is shared by the test binary, so every assertion compares a series before and after.

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// failures is the current value of state_transition_failures_total{machine,from,to}.
func failures(machine, from, to string) float64 {
	return metrics.Value("state_transition_failures_total", map[string]string{"machine": machine, "from": from, "to": to})
}

// TestFR_RV_1_TransitionFailure_ClaimNotInReview_Integration: the third vote of an open panel whose claim is no longer
// in_review (an invariant break, forced here) is 409 ILLEGAL_STATE_TRANSITION with nothing written, and counts
// {machine="claim", from=<the claim's state>, to=<the target the votes decided>}: three identical votes → C2 →
// provisional.
func TestFR_RV_1_TransitionFailure_ClaimNotInReview_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	reviewers := keys(tasks)
	sortStrings(reviewers)
	for _, r := range reviewers[:2] {
		require.Equal(t, http.StatusOK, h.vote(r, tasks[r], "supported", "").Code)
	}
	h.exec(`UPDATE claims SET verdict_state = 'no_verdict', version = version + 1 WHERE id = $1`, c)

	before := failures(MachineClaim, "no_verdict", "provisional")
	w := h.vote(reviewers[2], tasks[reviewers[2]], "supported", "")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "ILLEGAL_STATE_TRANSITION")
	assert.Equal(t, before+1, failures(MachineClaim, "no_verdict", "provisional"))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_votes WHERE id = $1 AND status = 'assigned'`, tasks[reviewers[2]]),
		"the vote was rolled back")
}

// TestFR_RV_1_TransitionFailure_NotCounted_Integration: a second vote on a voted task is an "already done" answer
// (409, not counted).
func TestFR_RV_1_TransitionFailure_NotCounted_Integration(t *testing.T) {
	h := newHarness(t, 0)
	_, tasks := h.openPanel()
	r := keys(tasks)[0]
	require.Equal(t, http.StatusOK, h.vote(r, tasks[r], "supported", "").Code)
	before := failures(MachineReview, "voted", "voted")
	require.Equal(t, http.StatusConflict, h.vote(r, tasks[r], "refuted", "").Code)
	assert.Equal(t, before, failures(MachineReview, "voted", "voted"))
}

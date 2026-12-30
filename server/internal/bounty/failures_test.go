package bounty

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

func failures(from, to string) float64 {
	return metrics.Value("state_transition_failures_total", map[string]string{"machine": Machine, "from": from, "to": to})
}

// CI-O-010: every trigger has exactly one target state, so a refused transition names where it was going.
func TestStateTransitionFailure_TargetsAreUnique(t *testing.T) {
	for _, tr := range AllTriggers {
		to, ok := triggerTarget[tr]
		require.True(t, ok, "trigger %s has no single target", tr)
		require.NotEqual(t, StatusNone, to, tr)
	}
}

// CI-O-010: illegal counts state_transition_failures_total{machine="bounty",from,to} and returns the 409; refuse keeps
// the error it is given (the window-closed 409s).
func TestStateTransitionFailure_CountedWithStateLabels(t *testing.T) {
	before := failures("completed", "in_progress")
	err := illegal(StatusCompleted, TrigTake)
	require.ErrorIs(t, err, yterr.ErrIllegalState)
	require.Equal(t, before+1, failures("completed", "in_progress"))

	before = failures("pending_acceptance", "rejected")
	require.ErrorIs(t, refuse(StatusPendingAcceptance, TrigReject, errAcceptanceWindowClosed), errAcceptanceWindowClosed)
	require.Equal(t, before+1, failures("pending_acceptance", "rejected"))

	before = failures("none", "open")
	_ = illegal(StatusNone, TrigPublish)
	require.Equal(t, before+1, failures("none", "open"))
}

// The submit guard (steps 2–5) counts a submit on a bounty that is not in progress, and not a 403 or a deadline.
func TestStateTransitionFailure_SubmitGuard(t *testing.T) {
	taker := "01JH00000000000000000TAKER"
	b := bountydb.Bounty{ID: ids.NewULID(), TakerID: &taker, Status: string(StatusAIPrecheck), Deadline: time.Now().Add(time.Hour)}
	before := failures("ai_precheck", "ai_precheck")
	require.ErrorIs(t, submitAllowed(b, SubmitConfig{maxSubmissions: 3}, taker, b.Deadline), yterr.ErrIllegalState)
	require.Equal(t, before+1, failures("ai_precheck", "ai_precheck"))
	require.ErrorIs(t, submitAllowed(b, SubmitConfig{maxSubmissions: 3}, "someone-else", b.Deadline), yterr.ErrForbidden)
	require.Equal(t, before+1, failures("ai_precheck", "ai_precheck"))
}

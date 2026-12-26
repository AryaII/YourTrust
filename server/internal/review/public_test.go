package review

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// TestFR_RV_2_BuildClaimReviews: rows group into panels in the order given (round descending); result is the panel's
// Decide outcome (null for C3); closed_at is the newest vote time; nicknames come from the directory; no rows is an
// empty, non-nil list (JSON "items": []).
func TestFR_RV_2_BuildClaimReviews(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	row := func(panel string, round int32, reviewer, decision string, at time.Duration) reviewdb.ClosedPanelVotesRow {
		return reviewdb.ClosedPanelVotesRow{PanelID: panel, Round: round, ReviewerID: reviewer, Decision: decision,
			Reason: decision + " 的理由，至少十个字", VotedAt: t0.Add(at)}
	}
	rows := []reviewdb.ClosedPanelVotesRow{
		row("P2", 2, "A", DecisionRefuted, time.Hour),
		row("P2", 2, "B", DecisionSupported, 3*time.Hour),
		row("P2", 2, "C", DecisionRefuted, 2*time.Hour),
		row("P1", 1, "A", DecisionSupported, 0),
		row("P1", 1, "B", DecisionRefuted, time.Minute),
		row("P1", 1, "D", DecisionInsufficient, 2*time.Minute),
	}
	got := BuildClaimReviews(rows, map[string]string{"A": "甲", "B": "乙", "C": "丙", "D": "丁"})
	require.Len(t, got.Items, 2)
	p2, p1 := got.Items[0], got.Items[1]
	assert.Equal(t, "P2", p2.PanelId)
	assert.Equal(t, 2, p2.Round)
	require.NotNil(t, p2.Result)
	assert.Equal(t, oapi.ClaimReviewPanelResultRefuted, *p2.Result)
	assert.Equal(t, t0.Add(3*time.Hour), p2.ClosedAt, "the newest vote, not the last row")
	require.Len(t, p2.Votes, 3)
	assert.Equal(t, "甲", p2.Votes[0].Reviewer.Nickname)
	assert.Equal(t, "A", p2.Votes[0].Reviewer.Id)
	assert.Equal(t, oapi.ClaimReviewVoteDecisionRefuted, p2.Votes[0].Decision)
	assert.Equal(t, "refuted 的理由，至少十个字", p2.Votes[0].Reason)

	assert.Equal(t, "P1", p1.PanelId)
	assert.Nil(t, p1.Result, "one of each: C3, no verdict")
	assert.Equal(t, t0.Add(2*time.Minute), p1.ClosedAt)
	assert.Equal(t, "丁", p1.Votes[2].Reviewer.Nickname)

	empty := BuildClaimReviews(nil, nil)
	require.NotNil(t, empty.Items)
	assert.Empty(t, empty.Items)
}

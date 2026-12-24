//go:build integration

package claim

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// Three credibility levels (CI-O-003, migration 0009) on the claim page.

// TestFR_CL_3_PartlyCredibleBar_Integration: a partly_credible vote opens the stats like the other two values (spec
// 8.1: any credibility vote); the bar has three independent counts, a change between them moves only the two counts
// involved and never the like bar; claim.vote_count counts the partly_credible row; my_votes.credibility says
// partly_credible.
func TestFR_CL_3_PartlyCredibleBar_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	u, a, b := h.user(), h.user(), h.user()
	h.vote(c, a, "credibility", "credible")
	h.vote(c, b, "credibility", "not_credible")
	h.vote(c, b, "like", "like")

	require.Nil(t, h.detail(u, c).Stats, "not voted yet")
	h.vote(c, u, "credibility", "partly_credible")
	d := h.detail(u, c)
	one := 1
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, PartlyCredibleCount: &one, NotCredibleCount: 1,
		ParticipantCount: 3}), d.Stats, "partly_credible opens the stats; three parts")
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), d.MyVotes)
	require.Equal(t, 4, d.Claim.VoteCount, "a partly_credible vote is a vote row")

	h.vote(c, u, "credibility", "credible")
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 2, NotCredibleCount: 1, ParticipantCount: 3}),
		h.detail(u, c).Stats, "partly_credible -> credible: one count down, one up, likes untouched")
	h.vote(c, a, "credibility", "partly_credible")
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, PartlyCredibleCount: &one, NotCredibleCount: 1,
		ParticipantCount: 3}), h.detail(a, c).Stats)
	require.Nil(t, h.detail("", c).Stats, "guests still see none")
}

// TestFR_PL_3_PartlyCredibleOpensSummary_Integration (CI-O-003): a partly_credible vote counts as having voted for
// the AI summary, as credible and not_credible do: ai_summary_available is true and getAiSummary answers 503 while
// the summary is being made, not 403 VOTE_REQUIRED_FOR_SUMMARY.
func TestFR_PL_3_PartlyCredibleOpensSummary_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false)
	voter := h.user()
	require.Equal(t, http.StatusForbidden, h.summary(voter, c.ID).Code, "not voted yet")
	require.False(t, h.detail(voter, c.ID).AiSummaryAvailable)

	h.vote(c.ID, voter, "credibility", "partly_credible")
	require.True(t, h.detail(voter, c.ID).AiSummaryAvailable)
	require503(t, h.summary(voter, c.ID))
}

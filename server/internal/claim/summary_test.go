package claim

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestFR_PL_3_E58_WhoMaySee: the creator and a caller with a credibility vote; never a guest, a liker or a stranger.
func TestFR_PL_3_E58_WhoMaySee(t *testing.T) {
	const creator, other = "01JFQ0000000000000000000C1", "01JFQ0000000000000000000U1"
	credible := oapi.MyVotesCredibility("credible")
	for name, tc := range map[string]struct {
		v    Viewer
		mine oapi.MyVotes
		want bool
	}{
		"guest":            {Viewer{}, oapi.MyVotes{}, false},
		"stranger":         {Viewer{LoggedIn: true, UserID: other}, oapi.MyVotes{}, false},
		"like only":        {Viewer{LoggedIn: true, UserID: other}, oapi.MyVotes{Like: true}, false},
		"credibility vote": {Viewer{LoggedIn: true, UserID: other}, oapi.MyVotes{Credibility: &credible}, true},
		"creator":          {Viewer{LoggedIn: true, UserID: creator}, oapi.MyVotes{}, true},
		"guest with votes": {Viewer{UserID: other}, oapi.MyVotes{Credibility: &credible}, false},
	} {
		require.Equal(t, tc.want, CanSeeSummary(tc.v, creator, tc.mine), name)
	}
}

// TestFR_PL_3_SummaryCompletedSchema: Validate follows ai.summary_completed (ULIDs, hash pattern, maxLength in
// characters, tokens ≥ 0).
func TestFR_PL_3_SummaryCompletedSchema(t *testing.T) {
	ok := SummaryCompleted{TaskID: "01JFQ0000000000000000000T1", ClaimID: "01JFQ0000000000000000000C1",
		EvidenceHash: EvidenceHash(nil), Summary: strings.Repeat("字", SummaryMaxChars), Model: strings.Repeat("m", 64)}
	require.NoError(t, ok.Validate())
	for name, mut := range map[string]func(*SummaryCompleted){
		"task":      func(p *SummaryCompleted) { p.TaskID = "x" },
		"claim":     func(p *SummaryCompleted) { p.ClaimID = "" },
		"hash":      func(p *SummaryCompleted) { p.EvidenceHash = strings.ToUpper(p.EvidenceHash) },
		"summary":   func(p *SummaryCompleted) { p.Summary += "字" },
		"model":     func(p *SummaryCompleted) { p.Model += "m" },
		"tokens":    func(p *SummaryCompleted) { p.TokensOut = -1 },
		"not utf-8": func(p *SummaryCompleted) { p.Summary = "\xff" },
	} {
		p := ok
		mut(&p)
		require.ErrorIs(t, p.Validate(), ErrInvalidResult, name)
	}
}

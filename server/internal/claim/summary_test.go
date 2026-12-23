package claim

import (
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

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
		"tokens_in": func(p *SummaryCompleted) { p.TokensIn = math.MaxInt32 + 1 }, // the column is integer
	} {
		p := ok
		mut(&p)
		require.ErrorIs(t, p.Validate(), ErrInvalidResult, name)
	}
	require.NoError(t, ValidateFailure("01JFQ0000000000000000000T1", ""), "error_code has no minLength")
	require.ErrorIs(t, ValidateFailure("x", "INTERNAL"), ErrInvalidResult)
	require.ErrorIs(t, ValidateFailure("01JFQ0000000000000000000T1", strings.Repeat("字", 65)), ErrInvalidResult)
}

// TestFR_PL_3_E57_FailureWait: after ai-service's retryable codes the same hash waits SummaryRetryWait, after any
// other code (or an unknown or empty one) SummaryFailedWait; the server's own end states do not wait.
func TestFR_PL_3_E57_FailureWait(t *testing.T) {
	for code, want := range map[string]time.Duration{
		"MODEL_UNAVAILABLE": SummaryRetryWait, "BUDGET_EXHAUSTED": SummaryRetryWait, "INPUT_UNAVAILABLE": SummaryRetryWait,
		"INVALID_OUTPUT": SummaryFailedWait, "UNSUPPORTED_TASK": SummaryFailedWait, "INTERNAL": SummaryFailedWait,
		"SOMETHING_NEW": SummaryFailedWait, "": SummaryFailedWait,
		CodeTimedOut: 0, CodeStale: 0, CodeSuperseded: 0,
	} {
		require.Equal(t, want, failureWait(code), code)
	}
}

// TestFR_PL_3_E57_RetryAfterSeconds: Retry-After is whole seconds, rounded up, at least 1.
func TestFR_PL_3_E57_RetryAfterSeconds(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Second: "10", 1500 * time.Millisecond: "2", time.Millisecond: "1", 0: "1", -time.Second: "1",
	} {
		e := summaryUnavailable(d)
		require.Equal(t, http.StatusServiceUnavailable, e.Status)
		require.Equal(t, want, e.Headers["Retry-After"], d.String())
	}
}

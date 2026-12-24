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

// TestFR_PL_3_ReferencesSchema (CI-C-008 (9)): references is optional; at most 20 entries, n from 1 to 20 and a ULID
// evidence_id, or the whole result fails its schema.
func TestFR_PL_3_ReferencesSchema(t *testing.T) {
	ok := SummaryCompleted{TaskID: "01JFQ0000000000000000000T1", ClaimID: "01JFQ0000000000000000000C1",
		EvidenceHash: EvidenceHash(nil), Summary: "x", Model: "m",
		References: []SummaryReference{{N: 1, EvidenceID: "01JFQ0000000000000000000E1"}, {N: 20, EvidenceID: "01JFQ0000000000000000000E2"}}}
	require.NoError(t, ok.Validate())
	twentyOne := make([]SummaryReference, 21)
	for i := range twentyOne {
		twentyOne[i] = SummaryReference{N: i%20 + 1, EvidenceID: "01JFQ0000000000000000000E1"}
	}
	for name, refs := range map[string][]SummaryReference{
		"n 0":      {{N: 0, EvidenceID: "01JFQ0000000000000000000E1"}},
		"n 21":     {{N: 21, EvidenceID: "01JFQ0000000000000000000E1"}},
		"bad id":   {{N: 1, EvidenceID: "e1"}},
		"no id":    {{N: 1}},
		"21 items": twentyOne,
	} {
		p := ok
		p.References = refs
		require.ErrorIs(t, p.Validate(), ErrInvalidResult, name)
	}
}

// TestFR_PL_3_CheckReferences (CI-C-008 (9)): only entries that point to an active evidence item of the claim are
// kept; the markers of dropped entries and markers without an entry are removed from the text; an entry without a
// marker is dropped; an n given to two items is dropped; numbers are never changed.
func TestFR_PL_3_CheckReferences(t *testing.T) {
	const a, b, other = "01JFQ0000000000000000000EA", "01JFQ0000000000000000000EB", "01JFQ0000000000000000000XX"
	active := map[string]bool{a: true, b: true}
	ref := func(n int, id string) SummaryReference { return SummaryReference{N: n, EvidenceID: id} }
	type refs = []SummaryReference
	for name, tc := range map[string]struct {
		text, wantText string
		refs, wantRefs refs
	}{
		"all valid":            {"支持[1]，反对[2]。", "支持[1]，反对[2]。", refs{ref(2, b), ref(1, a)}, refs{ref(1, a), ref(2, b)}},
		"another claim's id":   {"支持[1]，反对[2]。", "支持[1]，反对。", refs{ref(1, a), ref(2, other)}, refs{ref(1, a)}},
		"marker without entry": {"支持[1][3]。", "支持[1]。", refs{ref(1, a)}, refs{ref(1, a)}},
		"no references":        {"支持[1]，见[2]。", "支持，见。", nil, refs{}},
		"no markers at all":    {"没有引用。", "没有引用。", nil, refs{}},
		"entry without marker": {"支持[1]。", "支持[1]。", refs{ref(1, a), ref(2, b)}, refs{ref(1, a)}},
		"gap kept":             {"[1] 与 [3]", "[1] 与 [3]", refs{ref(1, a), ref(3, b)}, refs{ref(1, a), ref(3, b)}},
		"one item twice":       {"[1][2]", "[1][2]", refs{ref(1, a), ref(2, a)}, refs{ref(1, a), ref(2, a)}},
		"same entry twice":     {"[1]", "[1]", refs{ref(1, a), ref(1, a)}, refs{ref(1, a)}},
		"one n, two items":     {"[1]和[2]", "和[2]", refs{ref(1, a), ref(1, b), ref(2, b)}, refs{ref(2, b)}},
		"one n, inactive twin": {"[1]和[2]", "和[2]", refs{ref(1, other), ref(1, a), ref(2, b)}, refs{ref(2, b)}},
		"not a plain number":   {"[01] 和 [1]", " 和 [1]", refs{ref(1, a)}, refs{ref(1, a)}},
		"huge number":          {"[99999999999999999999999]x", "x", nil, refs{}},
		"marker used twice":    {"[1]，又见[1]", "[1]，又见[1]", refs{ref(1, a)}, refs{ref(1, a)}},
		"other brackets stay":  {"【1】[a] [ 1]", "【1】[a] [ 1]", refs{ref(1, a)}, refs{}},
	} {
		text, got := CheckReferences(tc.text, tc.refs, active)
		require.Equal(t, tc.wantText, text, name)
		require.Equal(t, tc.wantRefs, got, name)
	}
}

// TestFR_PL_3_ReferencesServed: stored refs become AiSummary.references; none (a summary stored before migration
// 0010 has '[]') omits the field.
func TestFR_PL_3_ReferencesServed(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte(`[]`)} {
		got, err := apiReferences(raw)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	got, err := apiReferences([]byte(`[{"n":1,"evidence_id":"01JFQ0000000000000000000EA"}]`))
	require.NoError(t, err)
	require.Equal(t, &[]apiReference{{EvidenceId: "01JFQ0000000000000000000EA", N: 1}}, got)
}

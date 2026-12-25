package claim

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestFR_CL_1_VerdictStates (CI-C-010 (1)): open = no_verdict and in_review, provisional, final; nothing else is a
// filter (the states themselves are not accepted as values).
func TestFR_CL_1_VerdictStates(t *testing.T) {
	for f, want := range map[string][]string{
		"open":        {"no_verdict", "in_review"},
		"provisional": {"provisional"},
		"final":       {"final"},
	} {
		got, ok := VerdictStates(f)
		require.True(t, ok, f)
		require.Equal(t, want, got, f)
	}
	for _, f := range []string{"", "all", "OPEN", "no_verdict", "in_review"} {
		_, ok := VerdictStates(f)
		require.False(t, ok, f)
	}
	require.True(t, inStates(nil, "final"), "nil = every state")
	require.True(t, inStates([]string{"no_verdict", "in_review"}, "in_review"))
	require.False(t, inStates([]string{"provisional"}, "final"))
}

// TestFR_CL_2_ParseSearchVerdictFilter (CI-C-010 (1)): searchClaims reads verdict_filter into the states; absent =
// every state; an unknown value is 400 on the field.
func TestFR_CL_2_ParseSearchVerdictFilter(t *testing.T) {
	q, err := parseSearch(searchCtx("verdict_filter=open&q=%E7%96%AB%E8%8B%97"))
	require.NoError(t, err)
	require.Equal(t, []string{"no_verdict", "in_review"}, q.States)
	q, err = parseSearch(searchCtx("q=x"))
	require.NoError(t, err)
	require.Nil(t, q.States, "absent: no filter")
	for _, raw := range []string{"verdict_filter=", "verdict_filter=closed", "verdict_filter=final&verdict_filter=x"} {
		_, err := parseSearch(searchCtx(raw))
		if raw == "verdict_filter=final&verdict_filter=x" { // gin reads the first value, as for every other parameter
			require.NoError(t, err, raw)
			continue
		}
		require.Equal(t, []string{"verdict_filter:enum"}, fieldsOf(t, err), raw)
	}
}

// TestNfrEs_QueryBodyVerdictFilter (CI-C-010 (1)): the ES query filters verdict_state (a keyword field) with a terms
// filter, the same condition as the PostgreSQL fallback; without a filter there is none.
func TestNfrEs_QueryBodyVerdictFilter(t *testing.T) {
	raw, err := json.Marshal(esQuery(SearchQuery{Q: "疫苗", Page: 1, PageSize: 20, States: []string{"no_verdict", "in_review"}}))
	require.NoError(t, err)
	var b struct {
		Query struct {
			Bool struct {
				Filter []map[string]map[string]any `json:"filter"`
			} `json:"bool"`
		} `json:"query"`
	}
	require.NoError(t, json.Unmarshal(raw, &b))
	require.Equal(t, []map[string]map[string]any{
		{"term": {"status": "normal"}},
		{"terms": {"verdict_state": []any{"no_verdict", "in_review"}}},
	}, b.Query.Bool.Filter)

	raw, err = json.Marshal(esQuery(SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}))
	require.NoError(t, err)
	b.Query.Bool.Filter = nil
	require.NoError(t, json.Unmarshal(raw, &b))
	require.Len(t, b.Query.Bool.Filter, 1, "no verdict_filter: status only")
}

// TestFR_CL_3_CountsOldCacheEntry (CI-C-010, NFR-CACHE): a claim page cached before the three counts existed is not
// served (it is rebuilt with the real numbers); a current entry is served with them.
func TestFR_CL_3_CountsOldCacheEntry(t *testing.T) {
	stats := `"stats":{"like_count":0,"dislike_count":0,"credible_count":0,"partly_credible_count":0,"not_credible_count":0,"participant_count":0}`
	_, ok := decodePage(`{"claim":{},"creator_id":"u",` + stats + `}`)
	require.False(t, ok, "an entry from before CI-C-010 is rebuilt")
	_, ok = decodePage(`{"claim":{"sources_count":1,"recent_evidence":0},"creator_id":"u",` + stats + `}`)
	require.False(t, ok, "one count missing is enough")
	e, ok := decodePage(`{"claim":{"sources_count":2,"recent_participants":3,"recent_evidence":1},"creator_id":"u",` + stats + `}`)
	require.True(t, ok)
	require.Equal(t, 3, *e.Claim.RecentParticipants)
}

// TestFR_CL_1_CountsApply: the three counts are always sent, zeros included (a client never has to tell "none" from
// "older server").
func TestFR_CL_1_CountsApply(t *testing.T) {
	var s oapi.ClaimSummary
	summaryCounts{}.apply(&s)
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	for _, k := range []string{"sources_count", "recent_participants", "recent_evidence"} {
		require.Equal(t, float64(0), m[k], k)
	}
}

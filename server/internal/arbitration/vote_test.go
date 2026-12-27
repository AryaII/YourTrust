package arbitration

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-2 unit tests: the vote body, the kind rule, the weighted draw and the configuration bounds.

func TestFR_AR_2_ParseVote(t *testing.T) {
	r, err := ParseVote([]byte(`{"vote":"poster","reason":"  接单人提交的证据与验收标准不符  "}`))
	require.NoError(t, err)
	assert.Equal(t, VoteRequest{Vote: VotePoster, Reason: "接单人提交的证据与验收标准不符"}, r, "trimmed")
	_, err = ParseVote([]byte(`{"vote":"taker","reason":"` + strings.Repeat("理", 1000) + `"}`))
	assert.NoError(t, err, "1000 characters")
	_, err = ParseVote([]byte(`{"vote":"uphold","reason":"一二三四五六七八九十"}`))
	assert.NoError(t, err, "10 characters; the kind is checked against the case later")
	_, err = ParseVote([]byte("{\"vote\":\"poster\",\"reason\":\"第一行理由\\n第二行理由\"}"))
	assert.NoError(t, err, "a line break is allowed")
	r, err = ParseVote([]byte("{\"vote\":\"poster\",\"reason\":\"第一行理由\\r\\n第二行\\t理由\"}"))
	require.NoError(t, err, "CRLF and tab are allowed")
	assert.Equal(t, "第一行理由\n第二行\t理由", r.Reason, "CRLF becomes LF")

	for name, body := range map[string]string{
		"not json":     `vote=poster`,
		"array":        `[]`,
		"no vote":      `{"reason":"一二三四五六七八九十"}`,
		"unknown vote": `{"vote":"both","reason":"一二三四五六七八九十"}`,
		"vote number":  `{"vote":1,"reason":"一二三四五六七八九十"}`,
		"no reason":    `{"vote":"poster"}`,
		"9 chars":      `{"vote":"poster","reason":"一二三四五六七八九"}`,
		"1001 chars":   `{"vote":"poster","reason":"` + strings.Repeat("理", 1001) + `"}`,
		"control":      "{\"vote\":\"poster\",\"reason\":\"一二三四五六七八九十\\u0000\"}",
	} {
		_, err := ParseVote([]byte(body))
		var e *yterr.Error
		require.True(t, errors.As(err, &e), name)
		assert.Equal(t, http.StatusBadRequest, e.Status, name)
		assert.Equal(t, oapi.VALIDATIONFAILED, e.Code, name)
	}
}

func TestFR_AR_2_VoteFitsKind(t *testing.T) {
	assert.True(t, voteFitsKind(KindBounty, VoteTaker))
	assert.True(t, voteFitsKind(KindBounty, VotePoster))
	assert.False(t, voteFitsKind(KindBounty, VoteUphold))
	assert.False(t, voteFitsKind(KindBounty, VoteDismiss))
	assert.True(t, voteFitsKind(KindReview, VoteUphold))
	assert.True(t, voteFitsKind(KindReview, VoteDismiss))
	assert.False(t, voteFitsKind(KindReview, VotePoster))
	assert.False(t, voteFitsKind("other", VotePoster))

	var e *yterr.Error
	require.True(t, errors.As(errWrongKindVote(KindBounty), &e))
	assert.Equal(t, http.StatusUnprocessableEntity, e.Status, "ArbVoteRequest: a value of the wrong kind is 422")
	assert.Equal(t, oapi.VALIDATIONFAILED, e.Code)
}

// The draw always returns k distinct candidates in ascending id order, whatever the random source and workloads.
func TestFR_AR_2_DrawShape(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 500; i++ {
		n := 3 + r.IntN(10)
		cands := make([]string, n)
		open := map[string]int64{}
		for j := range cands {
			cands[j] = string(rune('A' + j))
			open[cands[j]] = int64(r.IntN(5))
		}
		got := Draw(cands, open, 3, r.Float64)
		require.Len(t, got, 3)
		assert.True(t, sort.StringsAreSorted(got))
		seen := map[string]bool{}
		for _, g := range got {
			assert.False(t, seen[g], "distinct")
			seen[g] = true
			assert.Contains(t, cands, g)
		}
	}
	assert.Equal(t, []string{"a", "b"}, Draw([]string{"a", "b"}, nil, 3, rand.Float64), "fewer than k: all of them")
	// uniform() may return 0: u = 1 - 0 = 1, the key is 1 and nothing divides by zero
	assert.Len(t, Draw([]string{"a", "b", "c", "d"}, nil, 3, func() float64 { return 0 }), 3)
}

// Fewer open seats, more weight: with equal workloads every candidate is drawn about equally often; a candidate with
// 9 open seats (weight 1/10) is drawn far less often than the others (weight 1).
func TestFR_AR_2_DrawWeights(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	cands := []string{"a", "b", "c", "d"}
	equal := map[string]int{}
	busy := map[string]int{}
	const runs = 20000
	for i := 0; i < runs; i++ {
		for _, g := range Draw(cands, nil, 3, r.Float64) {
			equal[g]++
		}
		for _, g := range Draw(cands, map[string]int64{"a": 9}, 3, r.Float64) {
			busy[g]++
		}
	}
	for _, c := range cands {
		assert.InDelta(t, 0.75, float64(equal[c])/runs, 0.02, "equal weights: each in 3 of 4 draws")
	}
	assert.Less(t, float64(busy["a"])/runs, 0.2, "9 open seats: rarely drawn")
	for _, c := range cands[1:] {
		assert.Greater(t, float64(busy[c])/runs, 0.9)
	}
}

func TestFR_AR_2_SetHelpers(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c"}, sortedSet([]string{"c", "a", "", "b", "a"}))
	assert.Equal(t, []string{"b", "d"}, without([]string{"a", "b", "c", "d"}, []string{"c", "a", "x"}))
}

type fakeParams map[string]int64

func (f fakeParams) Int(_ context.Context, key string) (int64, error) {
	v, ok := f[key]
	if !ok {
		return 0, errors.New("missing " + key)
	}
	return v, nil
}

// JSON: fakeParams holds integers only (mediationParams adds the ratio list).
func (f fakeParams) JSON(_ context.Context, key string, _ any) error {
	return errors.New("missing " + key)
}

// The seeded configuration loads; a panel size other than 3 or a statement period of 0 hours is refused.
func TestFR_AR_2_LoadConfig(t *testing.T) {
	ok := fakeParams{KeyPanelSize: 3, KeyMinReputation: 80, KeyMinReviews: 5, KeyStatementHours: 48}
	cfg, err := (&Service{Params: ok}).LoadConfig(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(80), cfg.MinReputation)
	assert.Equal(t, int64(5), cfg.MinReviews)
	assert.Equal(t, "48h0m0s", cfg.StatementTime.String())

	for key, v := range map[string]int64{KeyPanelSize: 5, KeyStatementHours: 0, KeyMinReviews: -1} {
		bad := fakeParams{}
		for k, x := range ok {
			bad[k] = x
		}
		bad[key] = v
		_, err := (&Service{Params: bad}).LoadConfig(context.Background())
		assert.Error(t, err, key)
	}
}

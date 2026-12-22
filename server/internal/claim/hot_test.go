package claim

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// seedHot is the hot.* seed of migration 0002.
var seedHot = HotConfig{WeightVote: 1, WeightComment: 2, WeightEvidence: 5, Window: 24 * time.Hour,
	HalfLife: 24 * time.Hour, Every: time.Minute, TopN: 100, PageSize: 20}

// TestFR_CL_1_HotScore: spec 13.2, (votes×1 + comments×2 + evidence×5) × 0.5^(hours since last ÷ 24), 2 decimals.
func TestFR_CL_1_HotScore(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                       string
		votes, comments, evidences int64
		age                        time.Duration
		want                       float64
	}{
		{"no participation", 0, 0, 0, 0, 0},
		{"no new participation, recent edit", 0, 0, 0, time.Minute, 0},
		{"weights, no decay", 3, 2, 1, 0, 12},
		{"one half-life", 3, 2, 1, 24 * time.Hour, 6},
		{"two half-lives", 3, 2, 1, 48 * time.Hour, 3},
		{"fractional hours, rounded to 2 decimals", 1, 0, 0, time.Hour, 0.97},
		{"rounds half up", 0, 0, 1, 90 * time.Hour, 0.37}, // 5 × 0.5^3.75 = 0.3716
		{"last activity after now counts as now", 1, 0, 0, -time.Hour, 1},
	} {
		got := HotScore(seedHot, tc.votes, tc.comments, tc.evidences, now.Add(-tc.age), now)
		require.InDelta(t, tc.want, got, 1e-9, tc.name)
		require.GreaterOrEqual(t, got, 0.0)
	}
	c := seedHot
	c.WeightVote, c.HalfLife = 3, 12*time.Hour // parameters, not constants
	require.InDelta(t, 0.75, HotScore(c, 1, 0, 0, now.Add(-24*time.Hour), now), 1e-9, "3 × 0.5^(24/12)")
}

// TestFR_CL_1_MaxPage: 100 claims at 20 per page is 5 pages (conventions §5); a partial last page counts.
func TestFR_CL_1_MaxPage(t *testing.T) {
	require.Equal(t, 5, seedHot.MaxPage())
	c := seedHot
	c.TopN = 101
	require.Equal(t, 6, c.MaxPage())
}

// TestFR_CL_1_E35_BoundedRedis: a Redis call that does not return within the bound is abandoned (errRedisSlow); a
// fast one returns its own result.
func TestFR_CL_1_E35_BoundedRedis(t *testing.T) {
	start := time.Now()
	release := make(chan struct{})
	defer close(release)
	err := boundedRedis(context.Background(), 50*time.Millisecond, func(context.Context) error {
		<-release // a socket that never answers and ignores the context
		return nil
	})
	require.ErrorIs(t, err, errRedisSlow)
	require.Less(t, time.Since(start), time.Second)

	boom := errors.New("boom")
	require.ErrorIs(t, boundedRedis(context.Background(), time.Second, func(context.Context) error { return boom }), boom)
	require.NoError(t, boundedRedis(context.Background(), time.Second, func(context.Context) error { return nil }))
}

func hotCtx(rawQuery string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/claims/hot?"+rawQuery, nil)
	return c
}

// TestFR_CL_1_ParseHotPage: page defaults to 1; anything but a positive integer is 400 on field page; a page too
// large for int is a page past the end (empty), not an error.
func TestFR_CL_1_ParseHotPage(t *testing.T) {
	for q, want := range map[string]int{"": 1, "page=1": 1, "page=5": 5, "page=6": 6, "page=99999999999999999999": maxHotPage,
		"page_size=50": 1} {
		got, err := parseHotPage(hotCtx(q))
		require.NoError(t, err, q)
		require.Equal(t, want, got, q)
	}
	for _, q := range []string{"page=0", "page=-1", "page=abc", "page=1.5", "page="} {
		_, err := parseHotPage(hotCtx(q))
		require.Equal(t, []string{"page:min_1"}, fieldsOf(t, err), q)
	}
}

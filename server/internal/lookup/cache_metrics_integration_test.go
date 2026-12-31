//go:build integration

package lookup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrCache_MetricsLookupBindings_Integration (CI-O-010): the first read of the claim ids bound to a URL is one
// miss of lookup_bindings, the second one hit; a lookup without Redis is a miss. The registry is shared by the test
// binary, so the test compares the values before and after each read; it does not run in parallel.
func TestNfrCache_MetricsLookupBindings_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	ctx := context.Background()
	h := mustNorm(t, "https://news.example.com/metrics/"+ids.NewULID())
	c := summaryOf("说法", false)
	f := &fakeClaims{bound: map[string][]string{h.URLHash: {c.Id}}, claims: map[string]oapi.ClaimSummary{c.Id: c}}
	t.Cleanup(func() { _ = ForgetURL(context.Background(), rdb, n, h.URLHash) })
	count := func(hit bool) float64 {
		result := "miss"
		if hit {
			result = "hit"
		}
		return metrics.Value("cache_requests_total", map[string]string{"cache": CacheName, "result": result})
	}
	read := func(s *Service) [2]float64 {
		h0, m0 := count(true), count(false)
		got, err := s.boundIDs(ctx, h.URLHash)
		require.NoError(t, err)
		require.Equal(t, []string{c.Id}, got)
		return [2]float64{count(true) - h0, count(false) - m0}
	}
	s := &Service{Claims: f, Redis: rdb, NS: n}
	require.Equal(t, [2]float64{0, 1}, read(s), "first read: one miss")
	require.Equal(t, [2]float64{1, 0}, read(s), "second read: one hit")
	require.Equal(t, [2]float64{0, 1}, read(&Service{Claims: f, NS: n}), "no Redis: a miss")
}

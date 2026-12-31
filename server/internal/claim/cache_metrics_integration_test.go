//go:build integration

package claim

import (
	"context"
	"io"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// cacheCount reads cache_requests_total for cache and result. The registry is shared by the whole test binary, so the
// tests below compare the value before and after a call, never an absolute number. None of them runs in parallel, so
// no other test reads a cache between the two values.
func cacheCount(cache string, hit bool) float64 {
	result := "miss"
	if hit {
		result = "hit"
	}
	return metrics.Value("cache_requests_total", map[string]string{"cache": cache, "result": result})
}

// cacheDelta runs fn and returns how many hits and misses of cache it counted.
func cacheDelta(t *testing.T, cache string, fn func()) (hits, misses float64) {
	t.Helper()
	h0, m0 := cacheCount(cache, true), cacheCount(cache, false)
	fn()
	return cacheCount(cache, true) - h0, cacheCount(cache, false) - m0
}

// TestNfrCache_MetricsClaimPage_Integration (CI-O-010): the first read of a claim page is one miss of claim_page, the
// second one hit; Redis absent is a miss too, as PageStats counts it.
func TestNfrCache_MetricsClaimPage_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, _ := e.claim(false)
	ctx := context.Background()
	read := func() {
		_, err := e.svc.Detail(ctx, guest, c)
		require.NoError(t, err)
	}
	h, m := cacheDelta(t, CacheNamePage, read)
	require.Equal(t, [2]float64{0, 1}, [2]float64{h, m}, "first read: one miss")
	h, m = cacheDelta(t, CacheNamePage, read)
	require.Equal(t, [2]float64{1, 0}, [2]float64{h, m}, "second read: one hit")

	noRedis := NewService(Deps{Pool: e.pool, NS: e.ns, Clock: e.svc.Clock, Log: logging.NewTo(io.Discard, "api-server", "error"),
		Users: e.svc.Users, Votes: e.votes})
	h, m = cacheDelta(t, CacheNamePage, func() {
		_, err := noRedis.Detail(ctx, guest, c)
		require.NoError(t, err)
	})
	require.Equal(t, [2]float64{0, 1}, [2]float64{h, m}, "no Redis: a miss")
}

// TestNfrCache_MetricsClaimCounts_Integration (CI-O-010): claim_counts counts one read per distinct claim of a list:
// two claims (one of them twice in the list) are two misses, then two hits; a claim dropped from the cache is a miss
// next to a hit.
func TestNfrCache_MetricsClaimCounts_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	a, _ := e.claim(false)
	b, _ := e.claim(false)
	ctx := context.Background()
	sc := SummaryCounts{Pool: e.pool, Redis: e.rdb, NS: e.ns, Clock: e.svc.Clock, Votes: votesAdapter{},
		Log: logging.NewTo(io.Discard, "api-server", "error")}
	fill := func(ids ...string) func() {
		return func() {
			items := make([]oapi.ClaimSummary, len(ids))
			for i, id := range ids {
				items[i] = oapi.ClaimSummary{Id: id}
			}
			require.NoError(t, sc.Fill(ctx, items))
		}
	}
	h, m := cacheDelta(t, CacheNameCounts, fill(a, b, a))
	require.Equal(t, [2]float64{0, 2}, [2]float64{h, m}, "two distinct claims, not cached")
	h, m = cacheDelta(t, CacheNameCounts, fill(a, b))
	require.Equal(t, [2]float64{2, 0}, [2]float64{h, m}, "both cached")
	PageCache{Redis: e.rdb, NS: e.ns}.Forget(ctx, b)
	h, m = cacheDelta(t, CacheNameCounts, fill(a, b))
	require.Equal(t, [2]float64{1, 1}, [2]float64{h, m}, "one forgotten")
}

// TestNfrCache_MetricsHotList_Integration (CI-O-010): a hot-list page with no ZSET built is one miss of hot_list
// (PostgreSQL answers, E35), the same page once the ZSET holds a claim is one hit. The test uses a namespace of its
// own below the test namespace, so the shared list of the other tests is not touched.
func TestNfrCache_MetricsHotList_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, _ := e.claim(false)
	ctx := context.Background()
	own := ns.NS("metrics" + ids.NewULID())
	if e.ns != "" {
		own = ns.NS(string(e.ns) + ":" + string(own))
	}
	t.Cleanup(func() { _ = e.rdb.Del(context.Background(), HotKey(own)).Err() })
	svc := NewService(Deps{Pool: e.pool, Redis: e.rdb, NS: own, Clock: e.svc.Clock,
		Log: logging.NewTo(io.Discard, "api-server", "error"), Users: e.svc.Users, Votes: e.votes})
	page := func() {
		_, err := svc.HotPage(ctx, seedHot, 1, nil)
		require.NoError(t, err)
	}
	h, m := cacheDelta(t, CacheNameHot, page)
	require.Equal(t, [2]float64{0, 1}, [2]float64{h, m}, "no ZSET: a miss")
	require.NoError(t, e.rdb.ZAdd(ctx, HotKey(own), goredis.Z{Score: 1, Member: c}).Err())
	h, m = cacheDelta(t, CacheNameHot, page)
	require.Equal(t, [2]float64{1, 0}, [2]float64{h, m}, "ZSET built: a hit")
}

//go:build integration

package claim

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrSec_PresignRateLimit_Integration (CI-B-007 (4)): against the real Redis, 50 parallel presignUpload calls of
// one user let exactly 30 through; the others get 429 RATE_LIMITED with Retry-After; another user is not affected;
// after an hour the window has room again.
func TestNfrSec_PresignRateLimit_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	up := &countingUploader{}
	e1 := presignEngine(t, rdb, n, clk, up)
	u := ids.NewULID()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), n.RedisKey("rl", "presign", u)).Err() })

	var ok, limited atomic.Int64
	var wg sync.WaitGroup
	retry := make(chan string, 50)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := presign(e1, u, presignOK)
			switch w.Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
				retry <- w.Header().Get("Retry-After")
			default:
				t.Errorf("status %d: %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	close(retry)
	require.Equal(t, int64(PresignPerHour), ok.Load())
	require.Equal(t, int64(50-PresignPerHour), limited.Load())
	require.Equal(t, int64(PresignPerHour), up.n.Load(), "refused requests sign nothing")
	for r := range retry {
		require.Equal(t, "3600", r)
	}

	require.Equal(t, http.StatusOK, presign(e1, ids.NewULID(), presignOK).Code, "another user")

	clk.Advance(time.Hour)
	require.Equal(t, http.StatusOK, presign(e1, u, presignOK).Code, "the window moved on")
}

// TestNfrSec_PresignRateLimit_SharedAcrossInstances_Integration: two limiters on one Redis and namespace (two API
// instances) share the count, and the key carries a TTL of one window (conventions §10: every key has a TTL).
func TestNfrSec_PresignRateLimit_SharedAcrossInstances_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	a := &Limiter{Redis: rdb, NS: n, Clock: clk}
	b := &Limiter{Redis: rdb, NS: n, Clock: clk}
	u := ids.NewULID()
	for i := range 4 {
		l := a
		if i%2 == 1 {
			l = b
		}
		allowed, _ := l.Allow(ctx, "presign", u, 4, time.Hour)
		require.True(t, allowed)
	}
	allowed, wait := b.Allow(ctx, "presign", u, 4, time.Hour)
	require.False(t, allowed)
	require.Equal(t, time.Hour, wait)

	key := n.RedisKey("rl", "presign", u)
	ttl, err := rdb.PTTL(ctx, key).Result()
	require.NoError(t, err)
	require.Greater(t, ttl, 59*time.Minute)
	require.LessOrEqual(t, ttl, time.Hour)
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })
}

// TestNfrSec_LimiterLateTimestamp_Integration: the Redis script never answers a wait longer than the window, also for
// a request whose time is before the oldest admitted one (its clock was read before the other request ran the script).
func TestNfrSec_LimiterLateTimestamp_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	subject := ids.NewULID()
	t.Cleanup(func() { _ = rdb.Del(context.Background(), n.RedisKey("rl", "late", subject)).Err() })
	t0 := time.Now().UTC()
	clk := &setClock{t: t0}
	l := &Limiter{Redis: rdb, NS: n, Clock: clk}
	ok, _ := l.Allow(ctx, "late", subject, 1, time.Minute)
	require.True(t, ok)
	clk.t = t0.Add(-500 * time.Millisecond)
	ok, wait := l.Allow(ctx, "late", subject, 1, time.Minute)
	require.False(t, ok)
	require.Equal(t, time.Minute, wait)
	require.Equal(t, "60", RetryAfter(wait))
}

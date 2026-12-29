package claim

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// countingUploader signs nothing; it counts the links it was asked for.
type countingUploader struct{ n atomic.Int64 }

func (u *countingUploader) PresignUpload(_ context.Context, userID string, _ Purpose, _ string, _ int64) (Upload, error) {
	u.n.Add(1)
	key := "evidence/" + userID + "/" + ids.NewULID()
	return Upload{Key: key, URL: "http://minio.invalid/" + key, Headers: map[string]string{}, Expires: 15 * time.Minute}, nil
}

// presignEngine mounts the claim module with up as the object store and rdb (namespace n) as the limiter's Redis
// (nil = none). presignUpload touches neither PostgreSQL nor the idempotency store, so no pool is needed.
func presignEngine(t *testing.T, rdb *goredis.Client, n ns.NS, clk clock.Clock, up Uploader) *gin.Engine {
	t.Helper()
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
		Uploads: up,
	})})
	return e
}

const presignOK = `{"filename":"截图.png","mime":"image/png","size_bytes":1024}`

func presign(e *gin.Engine, user, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/presign", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// TestNfrSec_PresignRateLimit_InProcessWindow: the in-process window (no Redis) admits FallbackLimit(30) = 15 per user
// per hour, refuses the next with the time until the oldest leaves, frees one slot per admitted request as it ages out,
// and keeps users apart.
func TestNfrSec_PresignRateLimit_InProcessWindow(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	l := &Limiter{Clock: clk}
	ctx := context.Background()
	require.Equal(t, int64(15), FallbackLimit(PresignPerHour))
	require.Equal(t, int64(1), FallbackLimit(1))

	for i := range 15 {
		ok, _ := l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
		require.True(t, ok, "request %d", i+1)
		clk.Advance(time.Minute)
	}
	ok, wait := l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	require.False(t, ok)
	require.Equal(t, 45*time.Minute, wait, "the first admitted request (08:00) leaves the window at 09:00; now is 08:15")
	ok, _ = l.Allow(ctx, "presign", "u2", PresignPerHour, time.Hour)
	require.True(t, ok, "another user has its own window")

	clk.Advance(45 * time.Minute) // 09:00: the 08:00 request has left
	ok, _ = l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	require.True(t, ok)
	ok, wait = l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	require.False(t, ok, "a sliding window: only one slot freed")
	require.Equal(t, time.Minute, wait)
}

// TestNfrSec_PresignRateLimit_MixedWindows (review finding): a sweep triggered by an action with a short window does
// not drop another action's entries that are still inside their own, longer window.
func TestNfrSec_PresignRateLimit_MixedWindows(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	l := &Limiter{Clock: clk}
	ctx := context.Background()
	for range 15 {
		ok, _ := l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
		require.True(t, ok)
	}
	for range 10 { // a 1-minute action used every 2 minutes: each call is past the sweep interval
		clk.Advance(2 * time.Minute)
		ok, _ := l.Allow(ctx, "vote", "u1", 30, time.Minute)
		require.True(t, ok)
	}
	ok, wait := l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	require.False(t, ok, "presign entries are 20 minutes old, still inside their hour")
	require.Equal(t, 40*time.Minute, wait)
}

// TestNfrSec_PresignRateLimit_ClientGone: a request whose context is already cancelled is refused and not counted.
func TestNfrSec_PresignRateLimit_ClientGone(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	l := &Limiter{Clock: clk}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		ok, _ := l.Allow(gone, "presign", "u1", PresignPerHour, time.Hour)
		require.False(t, ok)
	}
	for range 15 {
		ok, _ := l.Allow(context.Background(), "presign", "u1", PresignPerHour, time.Hour)
		require.True(t, ok, "cancelled requests used no quota")
	}
}

// TestNfrSec_PresignRateLimit_WarnThrottled: during a Redis outage the warning is logged at most once a minute.
func TestNfrSec_PresignRateLimit_WarnThrottled(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	var buf strings.Builder
	var mu sync.Mutex
	l := &Limiter{Redis: rdb, Clock: clk, Log: logging.NewTo(lockedWriter{&mu, &buf}, "api-server", "warn")}
	ctx := context.Background()
	for range 5 {
		l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	}
	clk.Advance(time.Minute)
	for range 5 {
		l.Allow(ctx, "presign", "u1", PresignPerHour, time.Hour)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, strings.Count(buf.String(), "redis unavailable"))
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *strings.Builder
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// TestNfrSec_PresignRateLimit_RetryAfter: whole seconds, rounded up, at least 1.
func TestNfrSec_PresignRateLimit_RetryAfter(t *testing.T) {
	require.Equal(t, "1", RetryAfter(0))
	require.Equal(t, "1", RetryAfter(time.Millisecond))
	require.Equal(t, "2", RetryAfter(1001*time.Millisecond))
	require.Equal(t, "2700", RetryAfter(45*time.Minute))
}

// TestNfrSec_PresignRateLimit_RedisDown: Redis failing (nothing listens on the address) does not disable the limit:
// the handler falls back to the stricter in-process window (15), the 16th link is 429 RATE_LIMITED with Retry-After,
// and refused requests ask the object store for nothing.
func TestNfrSec_PresignRateLimit_RedisDown(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	up := &countingUploader{}
	e := presignEngine(t, rdb, "", clk, up)
	u := ids.NewULID()
	for i := range 15 {
		w := presign(e, u, presignOK)
		require.Equal(t, http.StatusOK, w.Code, "request %d: %s", i+1, w.Body.String())
	}
	w := presign(e, u, presignOK)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"code":"RATE_LIMITED"`)
	require.Equal(t, "3600", w.Header().Get("Retry-After"))
	require.Equal(t, int64(15), up.n.Load())
}

// TestNfrSec_PresignRateLimit_InvalidNotCounted: a refused body (400) and a missing object store (503) use up none of
// the user's quota.
func TestNfrSec_PresignRateLimit_InvalidNotCounted(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	u := ids.NewULID()
	e := presignEngine(t, nil, "", clk, &countingUploader{})
	for range 40 {
		require.Equal(t, http.StatusBadRequest, presign(e, u, `{"mime":"text/html"}`).Code)
	}
	require.Equal(t, http.StatusOK, presign(e, u, presignOK).Code)

	none := presignEngine(t, nil, "", clk, nil)
	for range 40 {
		require.Equal(t, http.StatusServiceUnavailable, presign(none, u, presignOK).Code)
	}
}

// TestNfrSec_PresignRateLimit_InProcessParallel: 50 parallel requests of one user at the in-process limit (15) let
// exactly 15 through.
func TestNfrSec_PresignRateLimit_InProcessParallel(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	up := &countingUploader{}
	e := presignEngine(t, nil, "", clk, up)
	u := ids.NewULID()
	var ok, limited atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch presign(e, u, presignOK).Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int64(15), ok.Load())
	require.Equal(t, int64(35), limited.Load())
	require.Equal(t, int64(15), up.n.Load())
}

// TestNfrSec_LimiterFallbackPerAction: during a Redis outage each action has its own in-process map and cap. Filling
// one action with memWindowMax subjects (many client addresses on login) refuses new subjects of that action only;
// presign for a new user is still admitted (review finding on the NFR-SEC PR).
func TestNfrSec_LimiterFallbackPerAction(t *testing.T) {
	ctx := context.Background()
	l := &Limiter{Clock: clock.NewFake(time.Now().UTC())}
	for i := range memWindowMax {
		ok, _ := l.Allow(ctx, "login_ip", strconv.Itoa(i), 10, time.Minute)
		require.True(t, ok)
	}
	ok, _ := l.Allow(ctx, "login_ip", "one-more", 10, time.Minute)
	require.False(t, ok, "the login map is full")
	ok, _ = l.Allow(ctx, "presign", ids.NewULID(), PresignPerHour, time.Hour)
	require.True(t, ok, "another action is not affected")
}

// setClock is a clock whose time the test sets directly, also backwards.
type setClock struct{ t time.Time }

func (c *setClock) Now() time.Time { return c.t }

// TestNfrSec_LimiterLateTimestamp: Allow reads the clock before the in-process window takes its lock, so parallel
// requests can reach the window out of order. A request carrying a time before the last admitted one is treated as
// arriving at that later time: its wait is never longer than the window (Retry-After was 61 on a one-minute window
// in TestNfrSec_RegisterLoginIPLimitRedisDown_Integration), and the list stays ordered.
func TestNfrSec_LimiterLateTimestamp(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 23, 0, 0, 10, 0, time.UTC)
	clk := &setClock{t: t0}
	l := &Limiter{Clock: clk} // no Redis: the in-process window, limit 4 → 2 (FallbackLimit)
	ok, _ := l.Allow(ctx, "a", "s", 4, time.Minute)
	require.True(t, ok)
	clk.t = t0.Add(-500 * time.Millisecond) // read before the first request, admitted after it
	ok, _ = l.Allow(ctx, "a", "s", 4, time.Minute)
	require.True(t, ok)
	ok, wait := l.Allow(ctx, "a", "s", 4, time.Minute)
	require.False(t, ok)
	require.Equal(t, time.Minute, wait)
	require.Equal(t, "60", RetryAfter(wait))

	clk.t = t0.Add(time.Minute) // both admissions count as t0: both leave the window now
	for i := range 2 {
		ok, _ = l.Allow(ctx, "a", "s", 4, time.Minute)
		require.True(t, ok, "#%d", i+1)
	}
}

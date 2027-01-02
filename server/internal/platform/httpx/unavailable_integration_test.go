//go:build integration

package httpx

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestCI_O_016_PoolWaitIs503_Integration: a pool of 2 whose two connections are held elsewhere (the S1 retest had
// 24 of 24 acquired for minutes). 12 concurrent reads wait for a connection and give up at their deadline, in the two
// shapes the modules use: a read on its own bounded context (claim's page load, pageLoadTimeout) and a read on the
// request context that the client's deadline ends. Every one answers 503 SERVICE_UNAVAILABLE, none 500 INTERNAL;
// once the connections are back, the same route answers 200.
func TestCI_O_016_PoolWaitIs503_Integration(t *testing.T) {
	base := testenv.PG(t)
	cfg := base.Config().Copy()
	cfg.MaxConns, cfg.MinConns = 2, 0
	cfg.ConnConfig.Tracer = db.Tracer{}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	logBuf := &lockedBuffer{}
	e := NewEngine(logging.NewTo(logBuf, "api-server", "info"))
	read := func(ctx context.Context) error {
		var one int
		if err := pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
			return fmt.Errorf("get claim: %w", err) // as the modules wrap it
		}
		return nil
	}
	e.GET("/own-deadline", func(c *gin.Context) { // claim's loadPage: a shared read on a bounded context
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 300*time.Millisecond)
		defer cancel()
		if err := read(ctx); err != nil {
			WriteError(c, err)
			return
		}
		c.Status(http.StatusOK)
	})
	e.GET("/request-ctx", func(c *gin.Context) { // viewer status, my votes: a read on the request context
		if err := read(c.Request.Context()); err != nil {
			WriteError(c, err)
			return
		}
		c.Status(http.StatusOK)
	})
	get := func(path string) int {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
		return w.Code
	}

	held := make([]*pgxpool.Conn, 0, 2)
	var once sync.Once
	release := func() {
		once.Do(func() {
			for _, c := range held {
				c.Release()
			}
		})
	}
	t.Cleanup(release) // runs before pool.Close (cleanups run last-in first-out), which waits for every held connection
	for i := 0; i < 2; i++ {
		c, err := pool.Acquire(context.Background())
		require.NoError(t, err)
		held = append(held, c)
	}
	const n = 12
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := "/own-deadline"
			if i%2 == 1 {
				path = "/request-ctx"
			}
			statuses[i] = get(path)
		}(i)
	}
	wg.Wait()
	counts := map[int]int{}
	for _, s := range statuses {
		counts[s]++
	}
	keys := make([]int, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		t.Logf("pool full: status %d × %d", k, counts[k]) // the perf entry's table (docs/perf/entries)
	}
	require.Equal(t, map[int]int{http.StatusServiceUnavailable: n}, counts)

	// the client (or Nginx at proxy_read_timeout) goes away while the request waits: context.Canceled, still 503
	cctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/request-ctx", nil).WithContext(cctx))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)

	// CI-B-036 (4): each of these 503s is expected (no connection in time, or the caller left while waiting), so its
	// access log line is WARN with unavailable=timeout, never ERROR
	lines := requestLines(t, logBuf.snapshot())
	require.Len(t, lines, n+1)
	for _, l := range lines {
		require.EqualValues(t, http.StatusServiceUnavailable, l["status"])
		require.Equal(t, "warn", l["level"], l)
		require.Equal(t, "timeout", l["unavailable"], l)
	}

	release()
	require.Equal(t, http.StatusOK, get("/own-deadline"))
	require.Equal(t, http.StatusOK, get("/request-ctx"))
}

// TestCI_B_036_DatabaseDownIsError_Integration: PostgreSQL that refuses connections (a port nobody listens on) is a
// dependency that is really down: the module's 503 (lookup's shape, ErrUnavailable wrapping the cause) is logged at
// ERROR with unavailable=dependency, even though the request had a deadline.
func TestCI_B_036_DatabaseDownIsError_Integration(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://nobody:nothing@127.0.0.1:1/none?connect_timeout=2") // gitleaks:allow
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	logBuf := &lockedBuffer{}
	e := NewEngine(logging.NewTo(logBuf, "api-server", "info"))
	e.GET("/lookup", func(c *gin.Context) {
		var one int
		if err := pool.QueryRow(c.Request.Context(), "SELECT 1").Scan(&one); err != nil {
			WriteError(c, yterr.ErrUnavailable.Wrap(err))
			return
		}
		c.Status(http.StatusOK)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/lookup", nil).WithContext(ctx))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	lines := requestLines(t, logBuf.snapshot())
	require.Len(t, lines, 1)
	require.Equal(t, "error", lines[0]["level"], lines[0])
	require.Equal(t, "dependency", lines[0]["unavailable"], lines[0])
}

// lockedBuffer is a log sink that concurrent requests may write to.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// snapshot returns a copy of what was written so far.
func (b *lockedBuffer) snapshot() *bytes.Buffer {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.NewBuffer(append([]byte(nil), b.buf.Bytes()...))
}

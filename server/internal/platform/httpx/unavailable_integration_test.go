//go:build integration

package httpx

import (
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

	e := NewEngine(logging.NewTo(&discard{}, "api-server", "info"))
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

	release()
	require.Equal(t, http.StatusOK, get("/own-deadline"))
	require.Equal(t, http.StatusOK, get("/request-ctx"))
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

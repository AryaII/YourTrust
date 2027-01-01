//go:build integration

package httpx

import (
	"context"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

func probeOnTestDB(t *testing.T) (*pgxpool.Pool, *db.Probe) {
	t.Helper()
	base := testenv.PG(t) // skips when YT_TEST_PG_DSN is not set; migrates up
	probe, err := db.OpenProbe(os.Getenv("YT_TEST_PG_DSN"), 2*time.Second)
	require.NoError(t, err)
	t.Cleanup(probe.Close)
	return base, probe
}

// TestCI_A_034_ReadyzWithPoolFull_Integration: a request pool of 2 with both connections held (the S1 retest had 24 of
// 24 acquired for minutes). A postgres check through that pool, as /readyz had it before CI-A-034, answers 503 after
// the timeout although PostgreSQL is up; the check through the probe answers 200 at once.
func TestCI_A_034_ReadyzWithPoolFull_Integration(t *testing.T) {
	base, probe := probeOnTestDB(t)
	cfg := base.Config().Copy()
	cfg.MaxConns, cfg.MinConns = 2, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	var held []*pgxpool.Conn
	var once sync.Once
	release := func() {
		once.Do(func() {
			for _, c := range held {
				c.Release()
			}
		})
	}
	t.Cleanup(release) // before pool.Close, which waits for every held connection
	for i := 0; i < 2; i++ {
		c, err := pool.Acquire(context.Background())
		require.NoError(t, err)
		held = append(held, c)
	}

	const timeout = 500 * time.Millisecond
	before := readyzEngine(timeout, map[string]Check{"postgres": func(ctx context.Context) error { return db.Ping(ctx, pool) }})
	code, details, took := timedReadyz(t, before)
	t.Logf("pool full, check through the pool (before): %d in %s", code, took.Round(time.Millisecond))
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, map[string]any{"postgres": "unreachable"}, details["failed"])

	after := readyzEngine(timeout, map[string]Check{"postgres": probe.Ping})
	for i := 0; i < 5; i++ {
		code, _, took = timedReadyz(t, after)
		t.Logf("pool full, check through the probe (after), call %d: %d in %s", i+1, code, took.Round(time.Millisecond))
		require.Equal(t, http.StatusOK, code)
		require.Less(t, took, timeout)
	}
	release()
}

// TestCI_A_034_ProbeReconnects_Integration: the probe's connection is ended by the server, as a PostgreSQL restart
// ends it (pg_terminate_backend sends the same FATAL 57P01 admin_shutdown). The next /readyz answers 200 on a new
// connection, both right after (the broken connection was used less than a second before, so pgxpool does not ping
// it first: Probe.Ping tries once more) and after more than a second idle (pgxpool pings it and replaces it).
func TestCI_A_034_ProbeReconnects_Integration(t *testing.T) {
	base, probe := probeOnTestDB(t)
	e := readyzEngine(time.Second, map[string]Check{"postgres": probe.Ping})
	ctx := context.Background()

	backendPID := func() int32 {
		var pid int32
		require.NoError(t, base.QueryRow(ctx,
			`SELECT pid FROM pg_stat_activity WHERE application_name = $1 AND datname = current_database()`,
			db.ProbeApplicationName).Scan(&pid))
		return pid
	}
	terminate := func(pid int32) {
		var ok bool
		require.NoError(t, base.QueryRow(ctx, `SELECT pg_terminate_backend($1, 5000)`, pid).Scan(&ok))
		require.True(t, ok)
	}

	for _, idle := range []time.Duration{0, 1200 * time.Millisecond} {
		code, _, _ := timedReadyz(t, e)
		require.Equal(t, http.StatusOK, code)
		old := backendPID()
		terminate(old)
		time.Sleep(idle)
		code, _, took := timedReadyz(t, e)
		t.Logf("idle %s after the connection was ended: %d in %s", idle, code, took.Round(time.Millisecond))
		require.Equal(t, http.StatusOK, code)
		require.NotEqual(t, old, backendPID())
	}
}

package httpx

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

func readyzEngine(timeout time.Duration, checks map[string]Check) http.Handler {
	log := logging.NewTo(io.Discard, "api-server", "info")
	e := NewEngine(log)
	Health(e, log, timeout, checks)
	return e
}

func timedReadyz(t *testing.T, e http.Handler) (int, map[string]any, time.Duration) {
	t.Helper()
	start := time.Now()
	w := do(e, http.MethodGet, "/readyz", nil)
	took := time.Since(start)
	var details map[string]any
	if w.Code != http.StatusOK {
		details, _ = body(t, w)["details"].(map[string]any)
	}
	return w.Code, details, took
}

// TestCI_A_034_ReadyzChecksRunInParallel: three checks that each take until the deadline answer after one timeout,
// not three (they ran one after the other before CI-A-034: 3 × YT_READY_TIMEOUT, past the healthcheck's 3 s).
func TestCI_A_034_ReadyzChecksRunInParallel(t *testing.T) {
	const timeout = 300 * time.Millisecond
	untilDeadline := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	e := readyzEngine(timeout, map[string]Check{"postgres": untilDeadline, "redis": untilDeadline, "kafka": untilDeadline})
	code, details, took := timedReadyz(t, e)
	t.Logf("three checks blocked until the deadline, timeout %s: %d in %s", timeout, code, took.Round(time.Millisecond))
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, map[string]any{"postgres": "unreachable", "redis": "unreachable", "kafka": "unreachable"}, details["failed"])
	require.Less(t, took, 2*timeout)

	slowOK := func(context.Context) error { time.Sleep(timeout / 2); return nil }
	e = readyzEngine(timeout, map[string]Check{"postgres": slowOK, "redis": slowOK, "kafka": slowOK})
	code, _, took = timedReadyz(t, e)
	require.Equal(t, http.StatusOK, code)
	require.Less(t, took, timeout) // 3 × timeout/2 one after the other would pass the timeout
}

// TestCI_A_034_SlowCheckDoesNotPassTimeout: a check that ignores its context and hangs does not hold the answer past
// one timeout; it alone is reported, the others are judged on their own results.
func TestCI_A_034_SlowCheckDoesNotPassTimeout(t *testing.T) {
	const timeout = 200 * time.Millisecond
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	e := readyzEngine(timeout, map[string]Check{
		"postgres": func(context.Context) error { return nil },
		"redis":    func(context.Context) error { <-hang; return nil }, // ignores ctx
		"kafka":    func(context.Context) error { return nil },
	})
	code, details, took := timedReadyz(t, e)
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, map[string]any{"redis": "unreachable"}, details["failed"])
	require.Less(t, took, timeout+150*time.Millisecond)
}

// TestCI_A_034_ReadyzPostgresUnreachable: the probe of a process whose database cannot be reached answers 503 within
// the time limit, both when the connection is refused and when the host accepts and never answers. OpenProbe itself
// does not fail: the probe connects lazily, so such a process still starts.
func TestCI_A_034_ReadyzPostgresUnreachable(t *testing.T) {
	const timeout = 300 * time.Millisecond
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers the startup message
	require.NoError(t, err)
	accepted := make(chan net.Conn, 16)
	t.Cleanup(func() {
		_ = silent.Close()
		close(accepted)
		for c := range accepted {
			_ = c.Close()
		}
	})
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	refusedAddr := closed.Addr().String()
	require.NoError(t, closed.Close()) // nothing listens there any more: connection refused

	for _, tc := range []struct{ name, addr string }{{"silent", silent.Addr().String()}, {"refused", refusedAddr}} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := db.OpenProbe(fmt.Sprintf("postgres://probe@%s/yt?sslmode=disable&connect_timeout=30", tc.addr))
			require.NoError(t, err)
			t.Cleanup(probe.Close)
			e := readyzEngine(timeout, map[string]Check{"postgres": probe.Ping})
			code, details, took := timedReadyz(t, e)
			t.Logf("postgres %s: %d in %s", tc.name, code, took.Round(time.Millisecond))
			require.Equal(t, http.StatusServiceUnavailable, code)
			require.Equal(t, map[string]any{"postgres": "unreachable"}, details["failed"])
			require.Less(t, took, timeout+150*time.Millisecond)
		})
	}
}

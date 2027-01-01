package httpx

import (
	"context"
	"errors"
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
	const timeout = 500 * time.Millisecond
	untilDeadline := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	e := readyzEngine(timeout, map[string]Check{"postgres": untilDeadline, "redis": untilDeadline, "kafka": untilDeadline})
	code, details, took := timedReadyz(t, e)
	t.Logf("three checks blocked until the deadline, timeout %s: %d in %s", timeout, code, took.Round(time.Millisecond))
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, map[string]any{"postgres": "unreachable", "redis": "unreachable", "kafka": "unreachable"}, details["failed"])
	require.Less(t, took, 2*timeout) // one after the other: 3 × timeout

	const step = 150 * time.Millisecond
	slowOK := func(context.Context) error { time.Sleep(step); return nil }
	e = readyzEngine(time.Second, map[string]Check{"postgres": slowOK, "redis": slowOK, "kafka": slowOK})
	code, _, took = timedReadyz(t, e)
	require.Equal(t, http.StatusOK, code)
	require.Less(t, took, 3*step-50*time.Millisecond) // one after the other: 3 × step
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
	require.Less(t, took, timeout+500*time.Millisecond)
}

// silentListener accepts TCP connections and never answers the PostgreSQL startup message. Each accepted
// connection is sent on the returned channel (buffered; closed with the listener at the end of the test).
func silentListener(t *testing.T) (string, <-chan net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	accepted := make(chan net.Conn, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(accepted)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			select {
			case accepted <- c:
			default:
				_ = c.Close()
			}
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		for c := range accepted {
			_ = c.Close()
		}
	})
	return l.Addr().String(), accepted
}

// TestCI_A_034_ReadyzPostgresUnreachable: the probe of a process whose database cannot be reached answers 503 within
// the time limit, both when the connection is refused and when the host accepts and never answers. OpenProbe itself
// does not fail: the probe connects lazily, so such a process still starts.
func TestCI_A_034_ReadyzPostgresUnreachable(t *testing.T) {
	const timeout = 300 * time.Millisecond
	silentAddr, _ := silentListener(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	refusedAddr := closed.Addr().String()
	require.NoError(t, closed.Close()) // nothing listens there any more: connection refused

	for _, tc := range []struct{ name, addr string }{{"silent", silentAddr}, {"refused", refusedAddr}} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := db.OpenProbe(fmt.Sprintf("postgres://probe@%s/yt?sslmode=disable", tc.addr), timeout)
			require.NoError(t, err)
			t.Cleanup(probe.Close)
			e := readyzEngine(timeout, map[string]Check{"postgres": probe.Ping})
			code, details, took := timedReadyz(t, e)
			t.Logf("postgres %s: %d in %s", tc.name, code, took.Round(time.Millisecond))
			require.Equal(t, http.StatusServiceUnavailable, code)
			require.Equal(t, map[string]any{"postgres": "unreachable"}, details["failed"])
			require.Less(t, took, timeout+500*time.Millisecond)
		})
	}
}

// TestCI_A_034_ProbeConnectAttemptIsBounded: pgxpool connects on a context cut off from the caller's deadline, so
// /readyz returning at its deadline does not end the attempt. With a DSN that has no connect_timeout (as in
// .env.example), OpenProbe's bound still makes the client give up on a host that accepts and never answers: the
// probe's only slot is free again for the next /readyz (review finding on CI-A-034). Without the bound the attempt
// would wait for the server forever.
func TestCI_A_034_ProbeConnectAttemptIsBounded(t *testing.T) {
	const timeout = 300 * time.Millisecond
	addr, accepted := silentListener(t)
	probe, err := db.OpenProbe(fmt.Sprintf("postgres://probe@%s/yt?sslmode=disable", addr), timeout)
	require.NoError(t, err)
	t.Cleanup(probe.Close)
	e := readyzEngine(timeout, map[string]Check{"postgres": probe.Ping})
	code, _, _ := timedReadyz(t, e)
	require.Equal(t, http.StatusServiceUnavailable, code)

	var first net.Conn
	select {
	case first = <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("the probe never dialled")
	}
	start := time.Now()
	require.NoError(t, first.SetReadDeadline(time.Now().Add(5*time.Second)))
	buf := make([]byte, 1024)
	for { // the startup message arrives, then the client closes: EOF; a read timeout means the attempt is still open
		if _, err = first.Read(buf); err != nil {
			break
		}
	}
	var ne net.Error
	require.False(t, errors.As(err, &ne) && ne.Timeout(), "the connect attempt was still open after 5 s")
	t.Logf("the client gave up the silent connection %s after the first /readyz ended", time.Since(start).Round(time.Millisecond))
}

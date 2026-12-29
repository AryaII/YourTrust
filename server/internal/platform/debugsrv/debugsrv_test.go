package debugsrv

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// CI-O-007: an empty address starts nothing.
func TestDebugsrv_OffWhenEmpty(t *testing.T) {
	s, err := Start("", logging.NewTo(io.Discard, "api-server", "info"))
	require.NoError(t, err)
	require.Nil(t, s)
	require.NoError(t, s.Close())
}

// CI-O-007: in dev the listener answers the pprof index, a named profile and a short CPU profile.
func TestDebugsrv_AnswersInDev(t *testing.T) {
	var buf bytes.Buffer
	s, err := Start("127.0.0.1:0", logging.NewTo(&buf, "api-server", "info"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	base := "http://" + s.Addr()
	for _, p := range []string{"/debug/pprof/", "/debug/pprof/goroutine?debug=1", "/debug/pprof/heap", "/debug/pprof/profile?seconds=1"} {
		resp, err := http.Get(base + p) //nolint:noctx // test
		require.NoError(t, err, p)
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", p, b)
		require.NotEmpty(t, b, p)
	}
	require.Contains(t, buf.String(), "pprof listening")
}

// The listener's write timeout lets the default 30 s CPU profile finish (net/http/pprof refuses seconds >= WriteTimeout).
func TestDebugsrv_TimeoutsAllowA30sProfile(t *testing.T) {
	require.Greater(t, WriteTimeout, 30*time.Second+5*time.Second)
	s, err := Start("127.0.0.1:0", logging.NewTo(io.Discard, "worker", "info"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.Equal(t, WriteTimeout, s.srv.WriteTimeout)
	require.Equal(t, ReadHeaderTimeout, s.srv.ReadHeaderTimeout)
}

// Close cuts off a profile that is still running: a 60 s CPU profile does not hold up the process's shutdown.
func TestDebugsrv_CloseCutsOffARunningProfile(t *testing.T) {
	s, err := Start("127.0.0.1:0", logging.NewTo(io.Discard, "api-server", "info"))
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get("http://" + s.Addr() + "/debug/pprof/profile?seconds=60") //nolint:noctx // test
		if err == nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(300 * time.Millisecond) // the profile is running
	start := time.Now()
	require.NoError(t, s.Close())
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the running profile was not cut off by Close")
	}
	require.Less(t, time.Since(start), 5*time.Second)
}

// A busy address is an error at start, not a silent background failure.
func TestDebugsrv_ListenErrorAtStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	_, err = Start(ln.Addr().String(), logging.NewTo(io.Discard, "api-server", "info"))
	require.Error(t, err)
}

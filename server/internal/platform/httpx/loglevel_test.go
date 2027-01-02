package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"syscall"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// requestLines returns the access log lines (msg "http request") written to buf.
func requestLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		var m map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &m), sc.Text())
		if m["msg"] == "http request" {
			out = append(out, m)
		}
	}
	return out
}

// TestCI_B_036_ExpectedUnavailableIsWarn: the level of the access log line (docs/conventions.md §4, CI-B-036 (4)). A
// 503 SERVICE_UNAVAILABLE that is expected — a full gate or fallback (the module's busy error, which sets
// Retry-After), no pool connection or statement within the deadline, the caller gone while it waited — is WARN with
// unavailable=busy|timeout. A 503 of a dependency that is really down (a refused connection, a failed readiness check)
// is ERROR with unavailable=dependency; another 503 code (AI_UNAVAILABLE) and every 500 stay ERROR without the key.
// Statuses, codes and headers are the ones WriteError gave before this change.
func TestCI_B_036_ExpectedUnavailableIsWarn(t *testing.T) {
	gateBusy := yterr.ErrUnavailable.WithHeader("Retry-After", "1") // the shape of lookup.ErrLookupBusy, claim.ErrSearchBusy
	refused := &net0Error{syscall.ECONNREFUSED}
	aiDown := yterr.New(http.StatusServiceUnavailable, oapi.AIUNAVAILABLE, "AI 暂不可用").WithHeader("Retry-After", "30")
	cases := []struct {
		name        string
		err         error
		cancelled   bool // the request context is cancelled before the handler runs (the client left)
		status      int
		code        oapi.ErrorCode
		level       string
		unavailable any // nil: the key is absent
		retryAfter  string
	}{
		{"gate full", gateBusy, false, 503, oapi.SERVICEUNAVAILABLE, "warn", "busy", "1"},
		{"fallback ran out of time", gateBusy.Wrap(fmt.Errorf("search: %w", context.DeadlineExceeded)), false, 503, oapi.SERVICEUNAVAILABLE, "warn", "timeout", "1"},
		{"no pool connection in time", fmt.Errorf("get claim: %w", context.DeadlineExceeded), false, 503, oapi.SERVICEUNAVAILABLE, "warn", "timeout", ""},
		{"module 503 wrapping a deadline", yterr.ErrUnavailable.Wrap(context.DeadlineExceeded), false, 503, oapi.SERVICEUNAVAILABLE, "warn", "timeout", ""},
		{"caller gone while waiting", fmt.Errorf("viewer: %w", context.Canceled), true, 503, oapi.SERVICEUNAVAILABLE, "warn", "timeout", ""},
		{"dependency refused", yterr.ErrUnavailable.Wrap(fmt.Errorf("redis: %w", refused)), false, 503, oapi.SERVICEUNAVAILABLE, "error", "dependency", ""},
		{"module 503 without cause", yterr.ErrUnavailable, false, 503, oapi.SERVICEUNAVAILABLE, "error", "dependency", ""},
		{"AI unavailable is another code", aiDown, false, 503, oapi.AIUNAVAILABLE, "error", nil, "30"},
		{"internal", errors.New("boom"), false, 500, oapi.INTERNAL, "error", nil, ""},
		{"cancelled by us is a bug", fmt.Errorf("x: %w", context.Canceled), false, 500, oapi.INTERNAL, "error", nil, ""},
		{"client error", yterr.ErrNotFound, false, 404, oapi.NOTFOUND, "info", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			e := NewEngine(logging.NewTo(&buf, "api-server", "info"))
			e.GET("/x", func(c *gin.Context) { WriteError(c, tc.err) })
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.cancelled {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				req = req.WithContext(ctx)
			}
			series := map[string]string{"route": "/x", "method": "GET", "status": strconv.Itoa(tc.status)}
			before := metrics.Value("http_requests_total", series)
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code)
			// the metric counts the status, whatever the level of the line (conventions §4: metrics do not change)
			require.Equal(t, before+1, metrics.Value("http_requests_total", series))
			require.Equal(t, string(tc.code), body(t, w)["code"])
			require.Equal(t, tc.retryAfter, w.Header().Get("Retry-After"))
			lines := requestLines(t, &buf)
			require.Len(t, lines, 1)
			require.Equal(t, tc.level, lines[0]["level"])
			require.EqualValues(t, tc.status, lines[0]["status"])
			require.Equal(t, string(tc.code), lines[0]["error_code"])
			require.Equal(t, tc.unavailable, lines[0]["unavailable"])
		})
	}
}

// TestCI_B_036_PanicAndReadyzStayError: a panic (500) and a failed readiness check (the dependency is down) are ERROR.
func TestCI_B_036_PanicAndReadyzStayError(t *testing.T) {
	e, buf := newTestEngine(map[string]Check{"redis": func(context.Context) error { return errors.New("dial tcp: refused") }})
	require.Equal(t, http.StatusInternalServerError, do(e, http.MethodGet, "/api/v1/boom", nil).Code)
	require.Equal(t, http.StatusServiceUnavailable, do(e, http.MethodGet, "/readyz", nil).Code)
	lines := requestLines(t, buf)
	require.Len(t, lines, 2)
	require.Equal(t, "error", lines[0]["level"])
	require.Nil(t, lines[0]["unavailable"])
	require.Equal(t, "error", lines[1]["level"])
	require.Equal(t, "dependency", lines[1]["unavailable"])
}

// TestCI_B_036_ReadyzCallerGoneIsWarn: the healthcheck left before the checks ended; that says nothing about the
// dependency, so the line is WARN unavailable=timeout, not ERROR dependency.
func TestCI_B_036_ReadyzCallerGoneIsWarn(t *testing.T) {
	slow := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	e, buf := newTestEngine(map[string]Check{"postgres": slow})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	lines := requestLines(t, buf)
	require.Len(t, lines, 1)
	require.Equal(t, "warn", lines[0]["level"])
	require.Equal(t, "timeout", lines[0]["unavailable"])
}

// net0Error stands for a network error that is not a deadline (a refused connection).
type net0Error struct{ err error }

func (e *net0Error) Error() string { return "dial tcp 127.0.0.1:6379: " + e.err.Error() }
func (e *net0Error) Unwrap() error { return e.err }

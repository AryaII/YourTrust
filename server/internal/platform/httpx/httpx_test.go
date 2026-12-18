package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

func newTestEngine(checks map[string]Check) (*gin.Engine, *bytes.Buffer) {
	var buf bytes.Buffer
	log := logging.NewTo(&buf, "api-server", "info")
	e := NewEngine(log)
	Health(e, log, time.Second, checks)
	Mount(e, []Module{{Name: "boom", Register: func(r *Routes) {
		r.API.GET("/boom", func(*gin.Context) { panic("secret detail") })
	}}})
	return e, &buf
}

func do(e http.Handler, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func body(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	var m map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m), w.Body.String())
	return m
}

func TestHealthz(t *testing.T) {
	e, _ := newTestEngine(nil)
	w := do(e, http.MethodGet, "/healthz", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, true, body(t, w)["ok"])
	require.NotEmpty(t, w.Header().Get(HeaderRequestID))
}

func TestReadyzReportsFailedDependency(t *testing.T) {
	e, _ := newTestEngine(map[string]Check{
		"postgres": func(context.Context) error { return nil },
		"redis":    func(context.Context) error { return errors.New("dial tcp: refused") },
	})
	w := do(e, http.MethodGet, "/readyz", map[string]string{HeaderRequestID: "req-abcdef12"})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	m := body(t, w)
	require.Equal(t, "SERVICE_UNAVAILABLE", m["code"])
	require.Equal(t, "req-abcdef12", m["request_id"])
	require.Equal(t, map[string]any{"failed": map[string]any{"redis": "unreachable"}}, m["details"])
}

func TestReadyzOK(t *testing.T) {
	e, _ := newTestEngine(map[string]Check{"postgres": func(context.Context) error { return nil }})
	require.Equal(t, http.StatusOK, do(e, http.MethodGet, "/readyz", nil).Code)
}

func TestNotFoundBody(t *testing.T) {
	e, _ := newTestEngine(nil)
	w := do(e, http.MethodGet, "/api/v1/nope", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
	m := body(t, w)
	require.Equal(t, "NOT_FOUND", m["code"])
	require.NotEmpty(t, m["message"])
	require.Equal(t, w.Header().Get(HeaderRequestID), m["request_id"])
}

func TestPanicBecomesInternalWithoutLeak(t *testing.T) {
	e, logs := newTestEngine(nil)
	w := do(e, http.MethodGet, "/api/v1/boom", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, "INTERNAL", body(t, w)["code"])
	require.NotContains(t, w.Body.String(), "secret detail")
	require.Contains(t, logs.String(), `"route":"/api/v1/boom"`)
}

func TestMalformedRequestIDIsReplaced(t *testing.T) {
	e, _ := newTestEngine(nil)
	w := do(e, http.MethodGet, "/healthz", map[string]string{HeaderRequestID: "bad id\nwith newline"})
	require.Regexp(t, `^[0-9A-HJKMNP-TV-Z]{26}$`, w.Header().Get(HeaderRequestID))
}

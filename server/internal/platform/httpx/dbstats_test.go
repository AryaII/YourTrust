package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// requestLine returns the "http request" line of buf.
func requestLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	for _, l := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var m map[string]any
		require.NoError(t, json.Unmarshal(l, &m))
		if m["msg"] == "http request" {
			return m
		}
	}
	t.Fatalf("no http request line in %s", buf.String())
	return nil
}

// TestAccessLogDBStats_NoDatabase: a request that sends no statement logs db_queries 0 and db_ms 0 (CI-O-007).
func TestAccessLogDBStats_NoDatabase(t *testing.T) {
	e, buf := newTestEngine(nil)
	require.Equal(t, http.StatusOK, do(e, http.MethodGet, "/healthz", nil).Code)
	m := requestLine(t, buf)
	require.Equal(t, float64(0), m["db_queries"])
	require.Equal(t, float64(0), m["db_ms"])
}

// TestAccessLogDBStats_CountsStatements drives db.Tracer as pgx does, N times with the request context: the line
// says N; a statement run with another context is not counted. dbstats_integration_test.go runs real statements.
func TestAccessLogDBStats_CountsStatements(t *testing.T) {
	var buf bytes.Buffer
	e := NewEngine(logging.NewTo(&buf, "api-server", "info"))
	e.GET("/n", func(c *gin.Context) {
		tr := db.Tracer{}
		for i := 0; i < 4; i++ {
			ctx := tr.TraceQueryStart(c.Request.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT secret_column"})
			time.Sleep(time.Millisecond)
			tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
		}
		other := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{})
		tr.TraceQueryEnd(other, nil, pgx.TraceQueryEndData{})
		c.Status(http.StatusNoContent)
	})
	require.Equal(t, http.StatusNoContent, do(e, http.MethodGet, "/n", nil).Code)
	m := requestLine(t, &buf)
	require.Equal(t, float64(4), m["db_queries"])
	require.GreaterOrEqual(t, m["db_ms"].(float64), float64(4))
	require.NotContains(t, buf.String(), "secret_column")
}

// TestCI_D_017_LatencyMsThreeDecimals: latency_ms of the request line is milliseconds with microsecond precision, as
// db_ms (CI-D-017 (6)): a 1.5 ms handler logs at least 1.5, not the truncated 1, and the value has at most three
// decimals.
func TestCI_D_017_LatencyMsThreeDecimals(t *testing.T) {
	assert.Equal(t, 1.5, millis(1500*time.Microsecond))
	assert.Equal(t, 1.234, millis(1234567*time.Nanosecond), "the rest below a microsecond is truncated")
	assert.Equal(t, 0.0, millis(999*time.Nanosecond))
	assert.Equal(t, 250.0, millis(250*time.Millisecond))

	var buf bytes.Buffer
	e := NewEngine(logging.NewTo(&buf, "api-server", "info"))
	e.GET("/slow", func(c *gin.Context) {
		time.Sleep(1500 * time.Microsecond)
		c.Status(http.StatusNoContent)
	})
	require.Equal(t, http.StatusNoContent, do(e, http.MethodGet, "/slow", nil).Code)
	lat, ok := requestLine(t, &buf)["latency_ms"].(float64)
	require.True(t, ok, "latency_ms is a JSON number")
	require.GreaterOrEqual(t, lat, 1.5)
	assert.InDelta(t, math.Round(lat*1000), lat*1000, 1e-6, "at most three decimals: %v", lat)
}

// TestNoPprofOnAPIEngine: the API engine never serves pprof; it lives on the YT_DEBUG_ADDR listener only.
func TestNoPprofOnAPIEngine(t *testing.T) {
	e, _ := newTestEngine(nil)
	require.Equal(t, http.StatusNotFound, do(e, http.MethodGet, "/debug/pprof/", nil).Code)
	require.Equal(t, http.StatusNotFound, do(e, http.MethodGet, "/debug/pprof/goroutine", nil).Code)
}

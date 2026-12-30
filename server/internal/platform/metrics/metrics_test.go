package metrics_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

const rawID = "01JH0000000000000000000ABC"

func quiet() *gin.Engine { return httpx.NewEngine(logging.NewTo(io.Discard, "api-server", "info")) }

// scrape starts a listener on a free port, reads /metrics once and closes it.
func scrape(t *testing.T) string {
	t.Helper()
	s, err := metrics.Start("127.0.0.1:0", logging.NewTo(io.Discard, "api-server", "info"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	resp, err := http.Get("http://" + s.Addr() + metrics.Path) //nolint:noctx // test
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	require.Contains(t, resp.Header.Get("Content-Type"), "text/plain")
	return string(b)
}

// CI-O-010 (4): with YT_METRICS_ADDR empty nothing listens.
func TestMetrics_OffWhenEmpty(t *testing.T) {
	s, err := metrics.Start("", logging.NewTo(io.Discard, "api-server", "info"))
	require.NoError(t, err)
	require.Nil(t, s)
	require.NoError(t, s.Close())
}

// A bad or busy address is an error at start, so the process does not run half-configured.
func TestMetrics_ListenErrorAtStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	_, err = metrics.Start(ln.Addr().String(), logging.NewTo(io.Discard, "api-server", "info"))
	require.Error(t, err)
}

// CI-O-010 (4): a request, then a scrape that finds the route template and never the raw id; the duration histogram
// has the bucket bounds of 2.5 ms, 200 ms and 500 ms; Go's runtime and process collectors are there.
func TestMetrics_RequestThenScrapeShowsRouteTemplateNeverRawID(t *testing.T) {
	e := quiet()
	e.GET("/api/v1/things/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/things/"+rawID+"?q="+rawID, nil))
	require.Equal(t, http.StatusNoContent, w.Code)

	body := scrape(t)
	require.Contains(t, body, `http_requests_total{method="GET",route="/api/v1/things/:id",status="204"} `)
	require.Contains(t, body, `http_request_duration_seconds_bucket{method="GET",route="/api/v1/things/:id",le="0.0025"} `)
	require.Contains(t, body, `http_request_duration_seconds_bucket{method="GET",route="/api/v1/things/:id",le="0.2"} `)
	require.Contains(t, body, `http_request_duration_seconds_bucket{method="GET",route="/api/v1/things/:id",le="0.5"} `)
	require.NotContains(t, body, rawID)
	require.Contains(t, body, "go_goroutines ")
	require.Contains(t, body, "process_resident_memory_bytes ")
}

// A path that matches no route is counted as route="unmatched" (the raw path never becomes a label), and a method
// outside the closed set as OTHER.
func TestMetrics_UnmatchedPathAndUnknownMethodAreClosedLabels(t *testing.T) {
	const series = `http_requests_total{method="OTHER",route="unmatched",status="404"}`
	e := quiet()
	before := sample(t, scrape(t), series)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("BREW", "/no/such/"+rawID, nil))
	require.Equal(t, http.StatusNotFound, w.Code)
	body := scrape(t)
	require.Equal(t, before+1, sample(t, body, series))
	require.NotContains(t, body, rawID)
	require.NotContains(t, body, "BREW")
}

// CI-O-010 (4): the listener is not reachable on the API port: the API engine answers /metrics with 404.
func TestMetrics_NotServedOnTheAPIEngine(t *testing.T) {
	e := quiet()
	httpx.Health(e, logging.NewTo(io.Discard, "api-server", "info"), time.Second, nil)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, metrics.Path, nil))
	require.Equal(t, http.StatusNotFound, w.Code)
	require.NotContains(t, w.Body.String(), "go_goroutines")
}

// The listener serves /metrics only, nothing else (no pprof, no API).
func TestMetrics_ListenerServesOnlyMetrics(t *testing.T) {
	s, err := metrics.Start("127.0.0.1:0", logging.NewTo(io.Discard, "worker", "info"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	for _, p := range []string{"/", "/debug/pprof/", "/healthz", "/api/v1/wallet"} {
		resp, err := http.Get("http://" + s.Addr() + p) //nolint:noctx // test
		require.NoError(t, err, p)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusNotFound, resp.StatusCode, p)
	}
}

// CI-O-010 (3): CacheResult counts hits and misses under cache_requests_total{cache,result}. Like every test here it
// compares before and after, so it also passes with -count=2 (the registry lives as long as the test binary).
func TestMetrics_CacheResult(t *testing.T) {
	const hit, miss = `cache_requests_total{cache="test_cache",result="hit"}`, `cache_requests_total{cache="test_cache",result="miss"}`
	before := scrape(t)
	metrics.CacheResult("test_cache", true)
	metrics.CacheResult("test_cache", true)
	metrics.CacheResult("test_cache", false)
	after := scrape(t)
	require.Equal(t, sample(t, before, hit)+2, sample(t, after, hit))
	require.Equal(t, sample(t, before, miss)+1, sample(t, after, miss))
}

// The other named metrics appear with their labels once set.
func TestMetrics_NamedMetricsAppear(t *testing.T) {
	const failure = `state_transition_failures_total{from="completed",machine="test_machine",to="refunded"}`
	before := sample(t, scrape(t), failure)
	metrics.StateTransitionFailure("test_machine", "completed", "refunded")
	metrics.SetConsumerLag("test-group", "test.topic", 7)
	metrics.SetReconcileDiff(0)
	body := scrape(t)
	require.Equal(t, before+1, sample(t, body, failure))
	require.Contains(t, body, `kafka_consumer_lag{group="test-group",topic="test.topic"} 7`)
	require.Contains(t, body, "ledger_reconcile_diff 0")
}

// docs/deferred.md row 24: yt_kafka_dead_letters_total is served with exactly the labels group and topic (closed
// sets: the consumer group and the source topic of events/topics.yaml), counting one per call.
func TestMetrics_DeadLettersCounter(t *testing.T) {
	const series = `yt_kafka_dead_letters_total{group="test-group",topic="claim.events"}`
	before := sample(t, scrape(t), series)
	metrics.DeadLetter("test-group", "claim.events")
	metrics.DeadLetter("test-group", "claim.events")
	body := scrape(t)
	require.Equal(t, before+2, sample(t, body, series))
	require.Contains(t, body, "# TYPE yt_kafka_dead_letters_total counter")
}

// The test gauge and the test pool are registered once per test binary (a name, and the pool, are registered once
// per process), so the tests that use them pass with -count=2.
var (
	gaugeOnce sync.Once
	gaugeFail atomic.Bool
	poolOnce  sync.Once
	testPool  *pgxpool.Pool
)

// GaugeFunc: a read that works is exported; a failed read leaves the series out of that scrape (never a wrong 0).
func TestMetrics_GaugeFuncAbsentOnError(t *testing.T) {
	gaugeOnce.Do(func() {
		require.NoError(t, metrics.GaugeFunc("test_gauge_func", "test", func(ctx context.Context) (float64, error) {
			if _, ok := ctx.Deadline(); !ok {
				return 0, errors.New("no deadline")
			}
			if gaugeFail.Load() {
				return 0, errors.New("db down")
			}
			return 42, nil
		}, logging.NewTo(io.Discard, "worker", "info")))
	})
	gaugeFail.Store(false)
	require.Contains(t, scrape(t), "test_gauge_func 42")
	gaugeFail.Store(true)
	require.NotContains(t, scrape(t), "test_gauge_func ")
	gaugeFail.Store(false)
	require.Error(t, metrics.GaugeFunc("test_gauge_func", "test", nil, nil), "a name is registered once")
}

// db_pool_connections{state} comes from pool.Stat() without a query: a pool that has never connected reports 0 in use
// and its limit as max.
func TestMetrics_PoolConnections(t *testing.T) {
	poolOnce.Do(func() {
		cfg, err := pgxpool.ParseConfig("postgres://u@127.0.0.1:1/x?pool_max_conns=3") // never dialled, never closed
		require.NoError(t, err)
		testPool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		require.NoError(t, metrics.RegisterPool(testPool))
	})
	body := scrape(t)
	for _, want := range []string{
		`db_pool_connections{state="acquired"} 0`, `db_pool_connections{state="idle"} 0`,
		`db_pool_connections{state="constructing"} 0`, `db_pool_connections{state="max"} 3`,
	} {
		require.Contains(t, body, want)
	}
	require.Error(t, metrics.RegisterPool(testPool), "one pool per process")
}

// Value reads one series of a counter or a gauge; an unknown series is 0.
func TestMetrics_Value(t *testing.T) {
	l := map[string]string{"cache": "value_test", "result": "hit"}
	before := metrics.Value("cache_requests_total", l)
	metrics.CacheResult("value_test", true)
	require.Equal(t, before+1, metrics.Value("cache_requests_total", l))
	metrics.SetReconcileDiff(3)
	require.Equal(t, 3.0, metrics.Value("ledger_reconcile_diff", nil))
	metrics.SetReconcileDiff(0)
	require.Zero(t, metrics.Value("no_such_metric", nil))
}

// sample returns the value of the series line that starts with series (name and labels exactly as exported), or 0
// when the scrape does not have it.
func sample(t *testing.T, body, series string) float64 {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			f, err := strconv.ParseFloat(v, 64)
			require.NoError(t, err, line)
			return f
		}
	}
	return 0
}

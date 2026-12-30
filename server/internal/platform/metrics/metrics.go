// Package metrics is the Prometheus export of the API server and the worker (CI-O-010, docs/conventions.md §8): one
// registry per process, served as /metrics in the Prometheus text format on a listener of its own (YT_METRICS_ADDR,
// empty = off), never on the API engine, so no Nginx route reaches it. Unlike pprof (platform/debugsrv) it is allowed
// in every YT_ENV.
//
// Label values come from closed sets only: a route template, a status code, a state name, a cache name a module
// fixed in code. Never an id, an e-mail address, a URL or an error message: every distinct value is one more time
// series for ever. The functions below are always safe to call; with YT_METRICS_ADDR empty the values are kept in
// memory and nobody reads them (the cost is one map lookup and an atomic add, measured in docs/perf/entries/).
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Path is where the listener serves the metrics.
const Path = "/metrics"

// Timeouts of the listener. A scrape is small and fast; the scrape-time database gauges have their own deadline
// (GaugeTimeout).
const (
	ReadHeaderTimeout = 5 * time.Second
	ReadTimeout       = 10 * time.Second
	WriteTimeout      = 30 * time.Second
	IdleTimeout       = time.Minute
	// GaugeTimeout bounds one scrape-time read of a GaugeFunc (outbox_pending reads PostgreSQL).
	GaugeTimeout = 3 * time.Second
)

// DurationBuckets are the bounds of http_request_duration_seconds: they resolve the 2 to 5 ms the routes take today
// (1, 2.5, 5 ms) and the targets of NFR-PERF (200 ms for P95, 500 ms), with room above for a stalled request.
var DurationBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.2, 0.5, 1, 2.5, 5}

// Registry is the process's registry: Go's runtime and process collectors plus every metric of this package.
// Collectors registered later (RegisterPool, GaugeFunc) join it.
var Registry = prometheus.NewRegistry()

var (
	httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "HTTP requests answered, by route template, method and status code.",
	}, []string{"route", "method", "status"})
	httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "Time from the first middleware to the end of the handler, by route template and method.",
		Buckets: DurationBuckets,
	}, []string{"route", "method"})
	stateFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "state_transition_failures_total",
		Help: "Transitions refused with 409 ILLEGAL_STATE_TRANSITION, by state machine, current state and target state.",
	}, []string{"machine", "from", "to"})
	cacheRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "cache_requests_total",
		Help: "Cache reads, by cache name (listed in the owning module's README) and result (hit or miss).",
	}, []string{"cache", "result"})
	kafkaLag = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kafka_consumer_lag",
		Help: "Messages of the topic not yet committed by the consumer group in this process, summed over its partitions, as of the last fetch or commit.",
	}, []string{"group", "topic"})
	deadLetters = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "yt_kafka_dead_letters_total",
		Help: "Messages a consumer group gave up on and published to <topic>.dlq, by consumer group and source topic.",
	}, []string{"group", "topic"})
	reconcileDiff = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ledger_reconcile_diff",
		Help: "Differences found by the last ledger reconciliation of this worker (0 = consistent).",
	})
)

func init() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		httpRequests, httpDuration, stateFailures, cacheRequests, kafkaLag, deadLetters,
	) // reconcileDiff: at its first value (SetReconcileDiff)
}

// knownMethods closes the method label: anything else a client sends is counted as OTHER.
var knownMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodOptions: true,
}

// ObserveRequest counts one answered request and its duration. route must be the route template (or a fixed word
// such as "unmatched"), never the raw path; platform/httpx.AccessLog calls it on the same values as the request line.
func ObserveRequest(route, method string, status int, d time.Duration) {
	if !knownMethods[method] {
		method = "OTHER"
	}
	httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
	httpDuration.WithLabelValues(route, method).Observe(d.Seconds())
}

// StateTransitionFailure counts one refused transition of machine (bounty, arbitration, claim, …) from state from to
// state to; every value is a state name of docs/state-machines.md.
func StateTransitionFailure(machine, from, to string) {
	stateFailures.WithLabelValues(machine, from, to).Inc()
}

// CacheResult counts one read of cache: hit or miss. cache is a fixed name the owning module chooses and lists in its
// README (docs/conventions.md §8).
func CacheResult(cache string, hit bool) {
	result := "miss"
	if hit {
		result = "hit"
	}
	cacheRequests.WithLabelValues(cache, result).Inc()
}

// SetConsumerLag sets kafka_consumer_lag for group (the plain name of events/topics.yaml) and topic.
func SetConsumerLag(group, topic string, lag int64) {
	kafkaLag.WithLabelValues(group, topic).Set(float64(lag))
}

// DeadLetter counts one message that consumer group gave up on and that its dead-letter topic acknowledged
// (yt_kafka_dead_letters_total, docs/deferred.md row 24). group is the plain name of events/topics.yaml; topic is the
// source topic as consumed, the same value as the topic label of kafka_consumer_lag (the plain name of
// events/topics.yaml in CI and production, with the process's own YT_NS prefix in dev). Never a key or an offset.
func DeadLetter(group, topic string) {
	deadLetters.WithLabelValues(group, topic).Inc()
}

// SetReconcileDiff sets ledger_reconcile_diff to the number of differences of the last reconciliation. The gauge is
// registered at the first call, so a process that never reconciled (the API server, a worker before its first run)
// does not export a 0 that would read as "consistent".
func SetReconcileDiff(n int) {
	reconcileOnce.Do(func() { Registry.MustRegister(reconcileDiff) })
	reconcileDiff.Set(float64(n))
}

var reconcileOnce sync.Once

// Value returns the current value of the counter or gauge name whose labels are exactly labels (nil for a metric
// without labels), or 0 when that series does not exist yet. For tests of any module: take the value before and after
// the code under test and compare the difference (the registry is shared by the whole test binary).
func Value(name string, labels map[string]string) float64 {
	mfs, err := Registry.Gather()
	if err != nil {
		return 0
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if len(m.GetLabel()) != len(labels) {
				continue
			}
			match := true
			for _, lp := range m.GetLabel() {
				if v, ok := labels[lp.GetName()]; !ok || v != lp.GetValue() {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			if c := m.GetCounter(); c != nil {
				return c.GetValue()
			}
			return m.GetGauge().GetValue()
		}
	}
	return 0
}

// Handler serves Registry in the Prometheus text format on a mux of its own, at Path only.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(Path, promhttp.HandlerFor(Registry, promhttp.HandlerOpts{}))
	return mux
}

// Server is a running metrics listener.
type Server struct {
	srv *http.Server
	ln  net.Listener
}

// Start listens on addr and serves Handler until Close. An empty addr returns (nil, nil): the export is off. The
// listen error (address in use, bad address) is returned at once, so the process does not start half-configured.
func Start(addr string, log *slog.Logger) (*Server, error) {
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, srv: &http.Server{
		Handler:           Handler(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}}
	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics listener stopped", "err", err.Error())
		}
	}()
	log.Info("metrics listening (YT_METRICS_ADDR)", "addr", ln.Addr().String(), "path", Path)
	return s, nil
}

// Addr is the address the listener is bound to (with the real port when addr asked for :0).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the listener at once. Safe on a nil *Server.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	return s.srv.Close()
}

// GaugeFunc registers a gauge whose value read(ctx) computes at scrape time, within GaugeTimeout. A failed read
// leaves the gauge out of that scrape (absent, not a wrong 0) and logs a WARN; Prometheus marks the series stale.
// Register each name once per process (the worker's main does it at start); a second registration returns an error.
func GaugeFunc(name, help string, read func(ctx context.Context) (float64, error), log *slog.Logger) error {
	return Registry.Register(&gaugeFunc{name: name, desc: prometheus.NewDesc(name, help, nil, nil), read: read, log: log})
}

type gaugeFunc struct {
	name string
	desc *prometheus.Desc
	read func(ctx context.Context) (float64, error)
	log  *slog.Logger
}

func (g *gaugeFunc) Describe(ch chan<- *prometheus.Desc) { ch <- g.desc }

func (g *gaugeFunc) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), GaugeTimeout)
	defer cancel()
	v, err := g.read(ctx)
	if err != nil {
		g.log.Warn("metrics gauge not read", "metric", g.name, "err", err.Error())
		return
	}
	ch <- prometheus.MustNewConstMetric(g.desc, prometheus.GaugeValue, v)
}

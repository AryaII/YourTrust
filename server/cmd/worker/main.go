// Command worker runs the background jobs: outbox relay, timeout scans, reconciliation (agent A) and the
// cache/ES consumers (agent B). Each job lives in its own file in this directory and appends itself to `jobs`
// from an init function via register (AGENTS.md §3). Jobs so far: topup-close-scan (ledger_jobs.go), bounty-deadline-scan (bounty_jobs.go), agent A. Kafka consumers dead-letter through Deps.DLQ (dlq_job.go).
// The worker serves /healthz for the container healthcheck and shuts down cleanly on SIGTERM.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/debugsrv"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Job is one background loop. It must return when ctx is cancelled.
type Job struct {
	Name string
	Run  func(ctx context.Context, d Deps) error
}

// Deps are the shared handles a job gets.
type Deps struct {
	Cfg  config.Config
	Log  *slog.Logger
	Pool *pgxpool.Pool
	// DLQ is the dead-letter producer every Kafka consumer sets as kafka.Consumer.DLQ (NFR-MQ, dlq_job.go); nil
	// without brokers and in one-off commands.
	DLQ kafka.Producer
}

var jobs []Job

// checkMinIOPublicURL refuses to start on a bad YT_MINIO_PUBLIC_URL (or an empty one in production) and logs a WARN
// when it is empty elsewhere (config.CheckMinIOPublicURL), the same rule as the API server.
func checkMinIOPublicURL(cfg config.Config, log *slog.Logger) error {
	warn, err := cfg.CheckMinIOPublicURL()
	if err != nil {
		return err
	}
	if warn != "" {
		log.Warn(warn)
	}
	return nil
}

// register adds a job; call it from an init function in this package.
func register(j Job) { jobs = append(jobs, j) }

// commands are one-off tasks run as `worker <name>` instead of the jobs (for example reindex-claims, NFR-ES). They
// get the same Deps, run once and exit; no health server, no jobs.
var commands = map[string]func(ctx context.Context, d Deps) error{}

// registerCommand adds a one-off command; call it from an init function in this package.
func registerCommand(name string, run func(ctx context.Context, d Deps) error) { commands[name] = run }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("worker")
	if err != nil {
		return err
	}
	log := logging.New(cfg.Service, cfg.LogLevel)
	if len(os.Args) <= 1 { // the long-running worker; one-off commands sign no links
		if err := checkMinIOPublicURL(cfg, log); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()

	if len(os.Args) > 1 {
		cmd, ok := commands[os.Args[1]]
		if !ok {
			return fmt.Errorf("unknown command %q", os.Args[1])
		}
		return cmd(ctx, Deps{Cfg: cfg, Log: log, Pool: pool})
	}

	probe, err := db.OpenProbe(cfg.PGDSN, cfg.ReadyTimeout) // /readyz's own connection, outside the job pool (CI-A-034)
	if err != nil {
		return err
	}
	defer probe.Close()

	e := httpx.NewEngine(log)
	httpx.Health(e, log, cfg.ReadyTimeout, map[string]httpx.Check{
		"postgres": func(ctx context.Context) error { return probe.Ping(ctx) },
	})
	dbg, err := debugsrv.Start(cfg.DebugAddr, log) // pprof on its own listener; nil when YT_DEBUG_ADDR is empty (CI-O-007)
	if err != nil {
		return fmt.Errorf("YT_DEBUG_ADDR: %w", err)
	}
	defer func() { _ = dbg.Close() }()
	ms, err := startMetrics(cfg.MetricsAddr, pool, log) // /metrics on its own listener; nil when YT_METRICS_ADDR is empty (CI-O-010)
	if err != nil {
		return err
	}
	defer func() { _ = ms.Close() }()
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: e, ReadHeaderTimeout: cfg.ReadyTimeout * 5}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server", "err", err.Error())
			stop()
		}
	}()

	var wg sync.WaitGroup
	d := Deps{Cfg: cfg, Log: log, Pool: pool}
	if len(cfg.KafkaBrokers) > 0 {
		w := kafka.NewWriter(cfg.KafkaBrokers)
		defer func() { _ = w.Close() }()
		d.DLQ = w
	}
	for _, j := range jobs {
		wg.Add(1)
		go func(j Job) {
			defer wg.Done()
			if err := j.Run(ctx, d); err != nil && !errors.Is(err, context.Canceled) {
				log.Error("job stopped", "job", j.Name, "err", err.Error())
				stop()
			}
		}(j)
	}
	log.Info("worker started", "jobs", len(jobs), "ns", cfg.NS)
	<-ctx.Done()
	log.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	_ = srv.Shutdown(sctx)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-sctx.Done():
		return errors.New("jobs did not stop within YT_SHUTDOWN_TIMEOUT")
	}
	log.Info("stopped")
	return nil
}

// startMetrics registers the worker's own gauges (db_pool_connections of its pool; outbox_pending, counted at scrape
// time on the partial index of pending rows) and starts the /metrics listener at addr (CI-O-010). Empty addr: the
// gauges are registered, nothing listens and nothing is ever counted.
func startMetrics(addr string, pool *pgxpool.Pool, log *slog.Logger) (*metrics.Server, error) {
	if err := metrics.RegisterPool(pool); err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	if err := metrics.GaugeFunc("outbox_pending", "Outbox rows not yet relayed to Kafka (status pending).",
		func(ctx context.Context) (float64, error) {
			n, err := outbox.CountPending(ctx, pool)
			return float64(n), err
		}, log); err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	ms, err := metrics.Start(addr, log)
	if err != nil {
		return nil, fmt.Errorf("YT_METRICS_ADDR: %w", err)
	}
	return ms, nil
}

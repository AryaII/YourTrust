// Command api is the YourTrust HTTP API server.
//
//	api                  serve HTTP (default)
//	api serve            same
//	api migrate up       apply every migration in YT_MIGRATIONS_DIR
//	api migrate down     roll back one migration
//	api migrate version  print the current version
//	api healthcheck URL  exit 0 when URL answers 200 (container healthcheck)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/admin"
	"github.com/AryaII/yourtrust/server/internal/adminauth"
	"github.com/AryaII/yourtrust/server/internal/ai"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/moderation"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/debugsrv"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/review"
	"github.com/AryaII/yourtrust/server/internal/telemetry"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// modules is the one list of everything mounted on the API.
func modules(ad account.Deps, cd claim.Deps, vd vote.Deps, lkd lookup.Deps, ld ledger.Deps, bd bounty.Deps, rd review.Deps, rs *review.Service,
	td telemetry.Deps, nd notification.Deps, md moderation.Deps) []httpx.Module {
	bd, arbd := withArbitration(bd)
	return []httpx.Module{
		account.Module(ad), claim.Module(cd), vote.Module(vd), lookup.Module(lkd),
		bounty.Module(bd), ledger.Module(ld), arbitration.Module(arbd),
		review.Module(rd, rs), moderation.Module(md), admin.Module(), notification.Module(nd), ai.Module(),
		telemetry.Module(td),
	}
}

// wire builds every module with its dependencies and the one set of auth gates (newGates). serve and the FR-AC-8
// guest matrix test both call it, so the test checks the routes exactly as production mounts them. A module that
// needs auth.Optional, auth.RequireActive or auth.Admin takes the gates (a Deps field of type auth.Gates) and
// mounts gates.Optional(), gates.Active() or gates.AdminOnly().
func wire(cfg config.Config, pool *pgxpool.Pool, rdb *goredis.Client, nsp ns.NS, clk clock.Clock, log *slog.Logger) []httpx.Module {
	// one sliding-window limiter for the per-user request limit of the gates, the per-address auth limits and the
	// per-user vote limit (keys differ by action); module claim builds its own for its routes
	limiter := &claim.Limiter{Redis: rdb, NS: nsp, Clock: clk, Log: log}
	gates := newGates(cfg, pool, rdb, nsp, clk, log, limiter)
	verifier := gates.User
	mats, uploads, certMats := materialStore(nsp, cfg.MinIOPublicURL, log)
	// serve has refused to start on a bad key (checkCertDetailKey); here an error leaves the key nil, and
	// createCertification answers 503
	certKey, _, _ := cfg.CertDetailKeyBytes()
	rd := review.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log,
		Pages: claim.PageCache{Redis: rdb, NS: nsp, Log: log},
		Summaries: reviewSummaries{claim.LookupReader{Pool: pool,
			Counts: claim.SummaryCounts{Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Votes: claimVotes{}, Log: log}}},
	}
	reviews := review.NewService(rd) // also module claim's ReviewEntry: C1 after a createEvidence commit (FR-RV-1)
	mods := modules(account.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Verifier: verifier, Gates: gates, Log: log, JWTSecret: []byte(cfg.JWTSecret),
		LogoutVerifier: userJWT(cfg, rdb, nsp, clk, log),
		IPLimit:        limiter, Reviews: accountReviews{}, Authors: accountAuthors{pool: pool}, Unread: accountUnread{pool: pool},
		Pending: accountPending{pool: pool, clk: clk}, Ratings: newAccountRatings(pool, clk),
		CertDetailKey: certKey, CertMaterials: accountCertMaterials{certMats},
	}, claim.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, Users: account.Directory{}, Votes: claimVotes{},
		Materials: mats, Uploads: uploads, Search: claimSearcher(cfg.ESURL, pool, nsp, log), Tips: claimTips{},
		Reviews: reviews, Bounties: claimBounties{},
	}, vote.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, Claims: voteClaims{},
		Pages: votePages{claim.PageCache{Redis: rdb, NS: nsp, Log: log}}, Limit: limiter,
	}, lookup.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, Claims: claim.LookupReader{Pool: pool,
			Counts: claim.SummaryCounts{Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Votes: claimVotes{}, Log: log}},
		Judge: judgeClient(cfg.AIServiceToken, log),
	}, ledger.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log,
		GatewaySecret: []byte(cfg.GatewaySecret), PayURL: cfg.MockGatewayURL, MockGateway: cfg.MockGateway,
		Evidences: adapters.Evidences{},
	}, bounty.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, Directory: sqlDirectory{},
		Materials: bountyMaterials{mats},
	}, rd, reviews, telemetryDeps(cfg, pool, nsp, clk, gates, log), notification.Deps{Pool: pool, Clock: clk, Gates: gates, Log: log},
		moderation.Deps{Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, Targets: moderationTargets{}})
	return append(mods, adminauth.Module(adminAuthDeps(cfg, pool, rdb, nsp, clk, log, gates, limiter)))
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "healthcheck" { // container healthcheck: no config needed, distroless has no curl
		return healthcheck(args[1])
	}
	cfg, err := config.Load("api-server")
	if err != nil {
		return err
	}
	log := logging.New(cfg.Service, cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(ctx, cfg, log)
	case "admin-create":
		return adminCreate(ctx, cfg, log, args[1:], os.Stdin, os.Stdout)
	case "migrate":
		if len(args) != 2 {
			return errors.New("usage: api migrate up|down|version")
		}
		out, err := db.Migrate(ctx, cfg.PGDSN, cfg.MigrationsDir, args[1])
		if err != nil {
			return err
		}
		log.Info("migrate "+args[1], "result", out)
		return nil
	default:
		return fmt.Errorf("unknown command %q (serve | migrate up|down|version | admin-create)", cmd)
	}
}

func healthcheck(url string) error {
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url) //nolint:noctx // one-shot probe
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", url, resp.StatusCode)
	}
	return nil
}

// MinSecretBytes is the shortest accepted HMAC key: HS256 and HMAC-SHA256 keys shorter than the 32-byte hash output
// weaken the MAC (RFC 7518 §3.2 requires a key of at least the hash size for HS256).
const MinSecretBytes = 32

// checkSecrets refuses to start with a missing or short secret. Without them every login-only endpoint would answer
// 401 and every top-up callback 500; a short key is guessable. Only names and lengths are reported, never values.
// AI_SERVICE_TOKEN may be empty (every internal request is then refused), but when it is set it must be as long as
// the others (CI-B-012 (3)).
func checkSecrets(cfg config.Config) error {
	var bad []string
	for _, s := range []struct {
		name, val string
		optional  bool
	}{
		{"YT_JWT_SECRET", cfg.JWTSecret, false}, {"YT_GATEWAY_SECRET", cfg.GatewaySecret, false},
		{"AI_SERVICE_TOKEN", cfg.AIServiceToken, true},
	} {
		if s.optional && s.val == "" {
			continue
		}
		if len(s.val) < MinSecretBytes {
			bad = append(bad, fmt.Sprintf("%s (%d bytes)", s.name, len(s.val)))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("secrets must be at least %d bytes: %s", MinSecretBytes, strings.Join(bad, ", "))
	}
	return nil
}

// checkMinIOPublicURL refuses to start on a bad YT_MINIO_PUBLIC_URL (or an empty one in production) and logs a WARN
// when it is empty elsewhere (config.CheckMinIOPublicURL).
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

// checkCertDetailKey refuses to start on a bad YT_CERT_DETAIL_KEY, or an empty one outside dev and ci, and logs one
// WARN when dev or ci falls back to the development key (config.CertDetailKeyBytes, CI-B-030 (2)). Neither the
// error nor the WARN carries the value.
func checkCertDetailKey(cfg config.Config, log *slog.Logger) error {
	_, warn, err := cfg.CertDetailKeyBytes()
	if err != nil {
		return err
	}
	if warn != "" {
		log.Warn(warn)
	}
	return nil
}

// checkAdminTOTPKey refuses to start on a bad YT_ADMIN_TOTP_KEY, or an empty one outside dev and ci, and logs one
// WARN when dev or ci falls back to the development key (config.AdminTOTPKeyBytes, CI-A-035 (2)). Neither carries the
// value.
func checkAdminTOTPKey(cfg config.Config, log *slog.Logger) error {
	_, warn, err := cfg.AdminTOTPKeyBytes()
	if err != nil {
		return err
	}
	if warn != "" {
		log.Warn(warn)
	}
	return nil
}

func serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	if err := checkSecrets(cfg); err != nil {
		return err
	}
	if err := checkMinIOPublicURL(cfg, log); err != nil {
		return err
	}
	if err := checkCertDetailKey(cfg, log); err != nil {
		return err
	}
	if err := checkAdminTOTPKey(cfg, log); err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	rdb := ytredis.New(ytredis.Options{Addr: cfg.RedisAddr, Username: cfg.RedisUsername, Password: cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()

	probe, err := db.OpenProbe(cfg.PGDSN, cfg.ReadyTimeout) // /readyz's own connection, outside the request pool (CI-A-034)
	if err != nil {
		return err
	}
	defer probe.Close()

	e := httpx.NewEngine(log)
	httpx.Health(e, log, cfg.ReadyTimeout, map[string]httpx.Check{
		"postgres": func(ctx context.Context) error { return probe.Ping(ctx) },
		"redis":    func(ctx context.Context) error { return ytredis.Ping(ctx, rdb) },
		"kafka":    func(ctx context.Context) error { return kafka.Ping(ctx, cfg.KafkaBrokers) },
	})
	mountAll(e, cfg, pool, rdb, ns.NS(cfg.NS), clock.Real{}, log)
	dbg, err := debugsrv.Start(cfg.DebugAddr, log) // pprof on its own listener; nil when YT_DEBUG_ADDR is empty (CI-O-007)
	if err != nil {
		return fmt.Errorf("YT_DEBUG_ADDR: %w", err)
	}
	defer func() { _ = dbg.Close() }()
	if err := metrics.RegisterPool(pool); err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	ms, err := metrics.Start(cfg.MetricsAddr, log) // /metrics on its own listener; nil when YT_METRICS_ADDR is empty (CI-O-010)
	if err != nil {
		return fmt.Errorf("YT_METRICS_ADDR: %w", err)
	}
	defer func() { _ = ms.Close() }()

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: e, ReadHeaderTimeout: cfg.ReadyTimeout * 5}
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr, "ns", cfg.NS)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	log.Info("stopped")
	return nil
}

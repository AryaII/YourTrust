package main

// Agent D (a3): `worker perf-compare` (`make perf-compare BASE=<commit>`), development only (docs/conventions.md
// §15, CI-O-006). It builds the API server from BASE (exported with `git archive` into a temporary directory: no
// worktree, nothing left in .git) and from the working tree, starts them one after the other on this namespace,
// and drives each with the Go driver (perf_driver.go): the same seed, a fixed rate, an unmeasured warm-up, RUNS
// runs each, the order alternating by round and the route caches cleared before every start (perf_compare_caches.go,
// CI-B-029 (2)) so that neither build profits from the other's warm caches or from drift. It prints the route
// fields of §15 (before, after, the difference) and the resource fields it can collect, and writes an entry.
//
// Refused unless YT_ENV is dev or ci, and when BASE and the working tree are on different migration versions, or the
// database is on another version than both.

import (
	"bufio"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/tools/perfkit"
)

const cmdPerfCompare = "perf-compare"

func init() {
	registerCommand(cmdPerfCompare, runPerfCompare)
}

var perfMigrationRe = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.up\.sql$`)

// perfMigrationVersion is the highest NNNN of the NNNN_name.up.sql files among names (base names); 0 for none.
func perfMigrationVersion(names []string) int {
	v := 0
	for _, n := range names {
		if m := perfMigrationRe.FindStringSubmatch(filepath.Base(n)); m != nil {
			if x, _ := strconv.Atoi(m[1]); x > v {
				v = x
			}
		}
	}
	return v
}

// checkPerfMigrations refuses a comparison of two builds on different migration versions (§15), and a database
// that is not on their version.
func checkPerfMigrations(base string, baseV, headV, dbV int) error {
	if baseV != headV {
		return fmt.Errorf("%s: refused: BASE %s is on migration %04d, the working tree on %04d; compare two builds on the same migration version (docs/conventions.md §15)",
			cmdPerfCompare, base, baseV, headV)
	}
	if dbV != headV {
		return fmt.Errorf("%s: refused: the database of YT_PG_DSN is on migration %04d, both builds on %04d: run make migrate (or measure on a database at %04d)",
			cmdPerfCompare, dbV, headV, headV)
	}
	return nil
}

// perfMix is the driver's mix for routes: the entries of every scenario whose "route" or "route/variant" is in
// routes, with their weights; with no routes, the mix of scenario.
func perfMix(cfg perfConfig, scenario string, routes []string) ([]perfMixEntry, error) {
	if len(routes) == 0 {
		sc, ok := cfg.Scenarios[scenario]
		if !ok || len(sc.Mix) == 0 {
			return nil, fmt.Errorf("scenario %q is not in perf/config.json", scenario)
		}
		return sc.Mix, nil
	}
	names := make([]string, 0, len(cfg.Scenarios))
	for n := range cfg.Scenarios {
		names = append(names, n)
	}
	slices.Sort(names)
	var mix []perfMixEntry
	for _, want := range routes {
		found := false
		for _, n := range names {
			if n == "s3_hot_vote" { // all-at-once, not a rate: its single entry repeats s2's like
				continue
			}
			if cfg.Scenarios[n].ReportOnly { // S6, S7, S8 repeat S1's and S2's entries with other weights
				continue
			}
			for _, e := range cfg.Scenarios[n].Mix {
				if (e.Route == want || e.name() == want) && !slices.ContainsFunc(mix, func(m perfMixEntry) bool { return m.name() == e.name() }) {
					mix, found = append(mix, e), true
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("ROUTES: %q is no route or route/variant of perf/config.json's scenarios", want)
		}
	}
	return mix, nil
}

// perfSide is one build's measurements over the runs.
type perfSide struct {
	Name    string // "before" or "after"
	Routes  [][]perfStat
	Res     []perfResources
	Dropped []int
	Logs    []perfLogStats
	Elapsed []time.Duration
}

// perfResources are the resource fields of §15 for one run; a field that could not be read has its reason in Missing.
type perfResources struct {
	CPUCores     float64 // server CPU seconds per measured second
	RSSMiB       float64 // the maximum of 1 s samples
	PGActive     int     // the maximum of 1 s samples of pg_stat_activity
	PGIdleInTx   int
	PGLockWait   int
	Scans        map[string][2]int64 // table → seq_scan, idx_scan over the run
	RedisHits    int64
	RedisMisses  int64
	OutboxBefore int64
	OutboxAfter  int64
	Missing      map[string]string
}

func (r *perfResources) miss(field string, err error) {
	if r.Missing == nil {
		r.Missing = map[string]string{}
	}
	if _, ok := r.Missing[field]; !ok {
		r.Missing[field] = err.Error()
	}
}

// perfLogStats is what the server's request log says about the measured requests of each route.
type perfLogStats struct {
	Lines     map[string]int     // request lines per route
	DBLines   map[string]int     // of those, the lines with db_queries and db_ms
	DBQueries map[string]float64 // summed
	DBMs      map[string]float64
	Latency   map[string]float64 // latency_ms summed over the lines with db fields
}

// perfLogRoute maps the gin route template of the request log to the route id of perf/config.json.
func perfLogRoutes(cfg perfConfig) map[string]string {
	out := map[string]string{}
	for id, r := range cfg.Routes {
		out[r.Method+" "+regexp.MustCompile(`\{([a-z_]+)\}`).ReplaceAllString(r.Path, ":$1")] = id
	}
	return out
}

// readPerfLog reads the API server's JSON log (docs/conventions.md §8): the lines `http request` between from and to.
func readPerfLog(r io.Reader, routes map[string]string, from, to time.Time) (perfLogStats, error) {
	st := perfLogStats{Lines: map[string]int{}, DBLines: map[string]int{}, DBQueries: map[string]float64{},
		DBMs: map[string]float64{}, Latency: map[string]float64{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var l struct {
			TS        time.Time `json:"ts"`
			Msg       string    `json:"msg"`
			Route     string    `json:"route"`
			Method    string    `json:"method"`
			LatencyMs *float64  `json:"latency_ms"`
			DBQueries *float64  `json:"db_queries"`
			DBMs      *float64  `json:"db_ms"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Msg != "http request" || l.TS.Before(from) || l.TS.After(to) {
			continue
		}
		id, ok := routes[l.Method+" "+l.Route]
		if !ok {
			continue
		}
		st.Lines[id]++
		if l.DBQueries != nil && l.DBMs != nil && l.LatencyMs != nil {
			st.DBLines[id]++
			st.DBQueries[id] += *l.DBQueries
			st.DBMs[id] += *l.DBMs
			st.Latency[id] += *l.LatencyMs
		}
	}
	return st, sc.Err()
}

func runPerfCompare(ctx context.Context, d Deps) error {
	if err := perfkit.EnvAllowed(cmdPerfCompare, os.Getenv("YT_ENV")); err != nil {
		return err
	}
	fs := flag.NewFlagSet(cmdPerfCompare, flag.ContinueOnError)
	base := fs.String("base", "", "the commit of the \"before\" build (required)")
	routesFlag := fs.String("routes", "", "comma separated route or route/variant ids of perf/config.json (default: the scenario's mix)")
	scenario := fs.String("scenario", "s1_read", "the scenario whose mix is sent when -routes is empty")
	qps := fs.Float64("qps", 100, "the fixed rate, requests per second (one that the before build passes)")
	seconds := fs.Int("seconds", 30, "measured seconds per run")
	runs := fs.Int("runs", 3, "runs per build")
	warmup := fs.Int("warmup", 5, "unmeasured seconds before each run")
	addr := fs.String("addr", "127.0.0.1:18090", "where the server under test listens")
	logLevel := fs.String("log-level", "info", "YT_LOG_LEVEL of the server under test (info: the request log is read)")
	configPath := fs.String("config", "../perf/config.json", "perf/config.json")
	seedPath := fs.String("seed", "../perf/.data/seed.json", "the seed file of make perf-seed")
	outDir := fs.String("out-dir", "../perf/.data", "where the entry file is written")
	name := fs.String("name", "", "topic of the entry file (default: compare-<base>)")
	agent := fs.String("agent", perfkit.AgentName(os.Getenv("YT_NS")), "agent name of the entry")
	if err := fs.Parse(os.Args[2:]); err != nil {
		return err
	}
	switch {
	case *base == "":
		return fmt.Errorf("%s: -base <commit> is required (make perf-compare BASE=<commit>)", cmdPerfCompare)
	case *qps <= 0 || *seconds < 1 || *runs < 1 || *warmup < 0:
		return fmt.Errorf("%s: -qps, -seconds and -runs must be positive", cmdPerfCompare)
	case time.Duration(*warmup+*seconds+60)*time.Second > account.MaxAccessTTL:
		return fmt.Errorf("%s: -warmup + -seconds is %d s: a run must end within the %s life of its tokens, with a minute to spare",
			cmdPerfCompare, *warmup+*seconds, account.MaxAccessTTL)
	}
	// a server left over from an interrupted run would answer /healthz and be measured instead of the new one
	if d.Cfg.NS == "" { // CI-B-029 (2): the caches are cleared by namespace prefix
		return fmt.Errorf("%s: %w", cmdPerfCompare, errPerfNoNamespace)
	}
	probe, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("%s: %s is in use (a server of an interrupted run?): %w", cmdPerfCompare, *addr, err)
	}
	_ = probe.Close()
	cfg, err := readPerfConfig(*configPath)
	if err != nil {
		return fmt.Errorf("%s: %w", cmdPerfCompare, err)
	}
	var routes []string
	for _, r := range strings.Split(*routesFlag, ",") {
		if r = strings.TrimSpace(r); r != "" {
			routes = append(routes, r)
		}
	}
	mix, err := perfMix(cfg, *scenario, routes)
	if err != nil {
		return fmt.Errorf("%s: %w", cmdPerfCompare, err)
	}

	// Versions first: nothing is built for a comparison that would be refused.
	baseSHA, err := perfkit.Git(ctx, "rev-parse", "--verify", "--short=12", *base+"^{commit}")
	if err != nil {
		return fmt.Errorf("%s: BASE %q: %w", cmdPerfCompare, *base, err)
	}
	baseFiles, err := perfkit.Git(ctx, "ls-tree", "--name-only", baseSHA, "db/migrations/")
	if err != nil {
		return fmt.Errorf("%s: %w", cmdPerfCompare, err)
	}
	headFiles, err := filepath.Glob("../db/migrations/*.up.sql")
	if err != nil {
		return err
	}
	var dbV int
	if err := d.Pool.QueryRow(ctx, "SELECT version FROM yt_migrate.schema_migrations").Scan(&dbV); err != nil {
		return fmt.Errorf("%s: the migration version of the database: %w", cmdPerfCompare, err)
	}
	if err := checkPerfMigrations(baseSHA, perfMigrationVersion(strings.Split(baseFiles, "\n")), perfMigrationVersion(headFiles), dbV); err != nil {
		return err
	}
	after := perfkit.GitCommit(ctx)

	raw, err := os.ReadFile(*seedPath)
	if err != nil {
		return fmt.Errorf("%s: %w (run make perf-seed first)", cmdPerfCompare, err)
	}
	var seed perfSeedFile
	if err := json.Unmarshal(raw, &seed); err != nil || seed.Version != perfSeedVersion || len(seed.Claims) == 0 ||
		len(seed.Users) <= seed.Authors {
		return fmt.Errorf("%s: %s is not a version %d seed file with claims and voters: run make perf-seed", cmdPerfCompare, *seedPath, perfSeedVersion)
	}
	userIDs := make([]string, len(seed.Users))
	for i, u := range seed.Users {
		userIDs[i] = u.ID
	}
	var present int
	if err := d.Pool.QueryRow(ctx, "SELECT count(*) FROM users WHERE id = ANY($1::bpchar[])", userIDs).Scan(&present); err != nil {
		return fmt.Errorf("%s: seed users: %w", cmdPerfCompare, err)
	}
	if present != len(userIDs) {
		return fmt.Errorf("%s: %d of the seed's %d users are gone from this database: run make perf-seed", cmdPerfCompare, len(userIDs)-present, len(userIDs))
	}
	// Both servers get a signing key (and a mock gateway key) of this comparison only, and the seed users' tokens are signed with it in
	// memory: the seed file and the environment's YT_JWT_SECRET are neither needed nor touched, nor printed.
	key := make([]byte, 32)
	if _, err := cryptorand.Read(key); err != nil {
		return err
	}
	jwtSecret := hex.EncodeToString(key)
	if _, err := cryptorand.Read(key); err != nil {
		return err
	}
	gatewaySecret := hex.EncodeToString(key) // the server refuses to start without one; no measured route uses it
	tokens := &account.Tokens{Secret: []byte(jwtSecret), Clock: clock.Real{}}

	tmp, err := os.MkdirTemp("", "yt-perf-compare-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	fmt.Fprintf(os.Stderr, "%s: building before (%s) and after (%s) in %s\n", cmdPerfCompare, baseSHA, after, tmp)
	if err := perfExport(ctx, baseSHA, tmp); err != nil {
		return fmt.Errorf("%s: %w", cmdPerfCompare, err)
	}
	beforeDir, afterDir := filepath.Join(tmp, "server"), "."
	bins := map[string]string{"before": filepath.Join(tmp, "api-before"), "after": filepath.Join(tmp, "api-after")}
	for side, dir := range map[string]string{"before": beforeDir, "after": afterDir} {
		if err := perfBuild(ctx, dir, bins[side]); err != nil {
			return fmt.Errorf("%s: build %s: %w", cmdPerfCompare, side, err)
		}
	}
	maxInFlight := max(int(*qps), 50)
	logRoutes := perfLogRoutes(cfg)
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()

	sides := map[string]*perfSide{"before": {Name: "before"}, "after": {Name: "after"}}
	dirs := map[string]string{"before": beforeDir, "after": afterDir}
	cleared := map[string][]int{}
	for run := 1; run <= *runs; run++ {
		for _, side := range perfSideOrder(run) { // CI-B-029 (2): alternate which build goes first
			// fresh 15-minute tokens for every run (account.MaxAccessTTL)
			if err := signPerfTokens(tokens, userIDs, &seed); err != nil {
				return fmt.Errorf("%s: %w", cmdPerfCompare, err)
			}
			// CI-B-029 (2): every run starts with cold caches, whichever build ran before it
			k, err := perfClearCaches(ctx, rdb, ns.NS(d.Cfg.NS))
			if err != nil {
				return fmt.Errorf("%s: run %d %s: %w", cmdPerfCompare, run, side, err)
			}
			cleared[side] = append(cleared[side], k)
			fmt.Fprintf(os.Stderr, "%s: run %d/%d, %s: %d cache keys cleared, %d s warm-up, %d s at %.0f QPS\n", cmdPerfCompare, run, *runs, side, k, *warmup, *seconds, *qps)
			logPath := filepath.Join(tmp, fmt.Sprintf("%s-%d.log", side, run))
			res, err := perfOneRun(ctx, perfRunSpec{
				Bin: bins[side], Dir: dirs[side], Addr: *addr, LogLevel: *logLevel, LogPath: logPath, JWTSecret: jwtSecret, GatewaySecret: gatewaySecret,
				Driver: newPerfDriver(cfg, seed, "http://"+*addr, maxInFlight), Mix: mix, QPS: *qps,
				Warmup: *warmup, Seconds: *seconds, MaxInFlight: maxInFlight, Pool: d.Pool,
				Redis: func(ctx context.Context) (string, error) { return rdb.Info(ctx, "stats").Result() },
			})
			if err != nil {
				return fmt.Errorf("%s: run %d %s: %w", cmdPerfCompare, run, side, err)
			}
			f, err := os.Open(logPath)
			if err != nil {
				return err
			}
			ls, err := readPerfLog(f, logRoutes, res.From, res.To)
			_ = f.Close()
			if err != nil {
				return fmt.Errorf("%s: server log: %w", cmdPerfCompare, err)
			}
			s := sides[side]
			stats := perfStats(res.Load.Samples, res.Load.Elapsed, func(x perfSample) string { return x.route })
			if all := stats[len(stats)-1]; all.Name == "all" { // per run, so position and build effects can be told apart
				fmt.Fprintf(os.Stderr, "%s: run %d/%d, %s: all P50 %.2f ms, P99 %.2f ms\n", cmdPerfCompare, run, *runs, side, all.P50, all.P99)
			}
			s.Routes = append(s.Routes, stats)
			s.Res = append(s.Res, res.Res)
			s.Dropped = append(s.Dropped, res.Load.Dropped)
			s.Logs = append(s.Logs, ls)
			s.Elapsed = append(s.Elapsed, res.Load.Elapsed)
		}
	}

	body := formatPerfCompare(sides["before"], sides["after"], *qps, *seconds)
	fmt.Print(body)
	topic := *name
	if topic == "" {
		topic = "compare-" + baseSHA[:8]
	}
	var mixNames []string
	for _, e := range mix {
		mixNames = append(mixNames, fmt.Sprintf("%s ×%g", e.name(), e.Weight))
	}
	var notFound []string
	for field, reason := range perfMissing(sides["before"], sides["after"]) {
		notFound = append(notFound, field+": "+reason)
	}
	slices.Sort(notFound)
	notFound = append(notFound, perfAlwaysMissing...)
	entry := perfkit.Entry{
		Agent: *agent, Kind: "route", Topic: topic, Date: time.Now(),
		Commits: fmt.Sprintf("before %s → after %s", baseSHA, after),
		Machine: perfkit.Machine() + "; the server under test, the driver and this tool share the CPUs",
		Data: fmt.Sprintf("the perf seed (%d users, %d claims, make perf-seed) plus what earlier runs wrote; mix: %s",
			len(seed.Users), len(seed.Claims), strings.Join(mixNames, ", ")),
		Command: fmt.Sprintf("make perf-compare BASE=%s ROUTES=%q QPS=%g SECONDS=%d RUNS=%d", *base, *routesFlag, *qps, *seconds, *runs),
		Runs: fmt.Sprintf("%d per build, the order alternating by round (before first in odd rounds, after first in even ones), "+
			"each after clearing this namespace's route caches (%s; keys cleared before: %v, after: %v) and %d s of unmeasured warm-up; medians of the runs shown",
			*runs, strings.Join(perfCachePatterns(ns.NS(d.Cfg.NS)), ", "), cleared["before"], cleared["after"], *warmup),
		Body: body, NotFound: notFound,
	}
	path, err := entry.Write(*outDir)
	if err != nil {
		return fmt.Errorf("%s: %w", cmdPerfCompare, err)
	}
	fmt.Fprintf(os.Stderr, "%s: entry written to %s (copy it to docs/perf/entries/ and fill in the reading)\n", cmdPerfCompare, path)
	return nil
}

// perfAlwaysMissing are the fields of §15 this version cannot collect at all, with the reason.
var perfAlwaysMissing = []string{
	"consumer lag: the tool reads no Kafka offsets, and the worker is not started for a route comparison (the server's metrics are not exported yet, deferred row 49)",
	"GC pauses, the wait for a pool connection: the server exports no metrics yet (deferred row 49)",
	"statement statistics: pg_stat_statements is not installed",
}

// perfExport writes the server/ tree of commit into dir/server (git archive | tar -x).
func perfExport(ctx context.Context, commit, dir string) error {
	archive := exec.CommandContext(ctx, "git", "-C", "..", "archive", "--format=tar", commit, "server")
	untar := exec.CommandContext(ctx, "tar", "-x", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	untar.Stdin = pipe
	var aerr, uerr strings.Builder
	archive.Stderr, untar.Stderr = &aerr, &uerr
	if err := untar.Start(); err != nil {
		return err
	}
	if err := archive.Run(); err != nil {
		_ = untar.Wait()
		return fmt.Errorf("git archive %s: %w %s", commit, err, aerr.String())
	}
	if err := untar.Wait(); err != nil {
		return fmt.Errorf("tar: %w %s", err, uerr.String())
	}
	return nil
}

// perfBuild builds ./cmd/api of the module in dir into out, with the toolchain and module cache of this process.
func perfBuild(ctx context.Context, dir, out string) error {
	abs, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", abs, "./cmd/api")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, out)
	}
	return nil
}

// perfRunSpec is one run of one build.
type perfRunSpec struct {
	Bin, Dir, Addr, LogLevel, LogPath string
	JWTSecret, GatewaySecret          string // this comparison's keys (never logged, never written)
	Driver                            *perfDriver
	Mix                               []perfMixEntry
	QPS                               float64
	Warmup, Seconds, MaxInFlight      int
	Pool                              *pgxpool.Pool
	Redis                             func(ctx context.Context) (string, error) // INFO stats
}

type perfRunResult struct {
	Load     perfLoad
	Res      perfResources
	From, To time.Time // the measured window
}

// perfOneRun starts the server, drives it, samples the resources, stops it.
func perfOneRun(ctx context.Context, s perfRunSpec) (perfRunResult, error) {
	var out perfRunResult
	logf, err := os.Create(s.LogPath)
	if err != nil {
		return out, err
	}
	defer func() { _ = logf.Close() }()
	cmd := exec.Command(s.Bin) //nolint:gosec // the binary this tool has just built into its own temporary directory
	cmd.Dir = s.Dir
	// the variables of this namespace (YT_PG_DSN, …) plus the address and log level of the run; never pprof's port,
	// which two servers one after the other could still hold
	cmd.Env = append(os.Environ(), "YT_HTTP_ADDR="+s.Addr, "YT_LOG_LEVEL="+s.LogLevel, "YT_DEBUG_ADDR=",
		"YT_JWT_SECRET="+s.JWTSecret, "YT_GATEWAY_SECRET="+s.GatewaySecret)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		return out, err
	}
	exited := make(chan struct{}) // closed when the process is gone; every reader sees it
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	}
	defer stop()
	if err := perfWaitHealthy(ctx, "http://"+s.Addr+"/healthz", exited); err != nil {
		if errors.Is(err, errPerfExited) {
			exit := "exit status 0"
			if waitErr != nil {
				exit = waitErr.Error()
			}
			err = fmt.Errorf("%w (%s); the end of its log: %s", err, exit, perfTail(s.LogPath, 1500))
		}
		return out, err
	}
	pid := cmd.Process.Pid
	r := &out.Res
	if err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE status = 'pending'").Scan(&r.OutboxBefore); err != nil {
		r.miss("outbox pending", err)
	}

	var (
		cpu0    float64
		tables0 map[string][2]int64
		info0   string
	)
	samplerDone := make(chan struct{})
	var wg sync.WaitGroup
	measure := func() { // after the warm-up: the differences cover the measured seconds only
		var err error
		// a backend flushes its table statistics about once a second, so a boundary is good to about a second
		if tables0, err = perfTableScans(ctx, s.Pool); err != nil {
			r.miss("seq_scan, idx_scan", err)
		}
		if info0, err = s.Redis(ctx); err != nil {
			r.miss("Redis keyspace_hits, keyspace_misses", err)
		}
		out.From = time.Now()
		if c, err := perfProcCPU(pid); err == nil {
			cpu0 = c
		} else {
			r.miss("server CPU", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-samplerDone:
					return
				case <-t.C:
				}
				if rss, err := perfProcRSS(pid); err == nil {
					r.RSSMiB = max(r.RSSMiB, rss)
				}
				var a, i, l int
				if err := s.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'active'),
					count(*) FILTER (WHERE state LIKE 'idle in transaction%'), count(*) FILTER (WHERE wait_event_type = 'Lock')
					FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`).Scan(&a, &i, &l); err == nil {
					r.PGActive, r.PGIdleInTx, r.PGLockWait = max(r.PGActive, a), max(r.PGIdleInTx, i), max(r.PGLockWait, l)
				} else {
					r.miss("PostgreSQL connections", err)
				}
			}
		}()
	}
	out.Load = s.Driver.run(ctx, s.Mix, s.QPS, s.Warmup, s.Seconds, s.MaxInFlight, measure)
	out.To = time.Now()
	if c, err := perfProcCPU(pid); err == nil && cpu0 > 0 {
		r.CPUCores = (c - cpu0) / out.Load.Elapsed.Seconds()
	}
	close(samplerDone)
	wg.Wait()
	if r.RSSMiB == 0 {
		r.miss("server memory", errors.New("no /proc sample of the server process"))
	}
	if info0 != "" {
		info1, err := s.Redis(ctx)
		h0, m0, e0 := perfRedisStats(info0)
		h1, m1, e1 := perfRedisStats(info1)
		if e := errors.Join(err, e0, e1); e != nil {
			r.miss("Redis keyspace_hits, keyspace_misses", e)
		} else {
			r.RedisHits, r.RedisMisses = h1-h0, m1-m0
		}
	}
	stop() // the server's connections close, and their backends flush their table statistics
	time.Sleep(1500 * time.Millisecond)
	if tables0 != nil {
		tables1, err := perfTableScans(ctx, s.Pool)
		if err != nil {
			r.miss("seq_scan, idx_scan", err)
		} else {
			r.Scans = map[string][2]int64{}
			for t, v := range tables1 {
				d := [2]int64{v[0] - tables0[t][0], v[1] - tables0[t][1]}
				if d[0] != 0 || d[1] != 0 {
					r.Scans[t] = d
				}
			}
		}
	}
	// after the scan snapshot, so that this count is not one of the outbox's scans; no worker runs, so stopping the
	// server changed nothing
	if err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE status = 'pending'").Scan(&r.OutboxAfter); err != nil {
		r.miss("outbox pending", err)
	}
	return out, nil
}

var errPerfExited = errors.New("the server exited before it was healthy")

// perfTail is the last n bytes of the file at path (the server's own log: it holds no secret, docs/conventions.md §8).
func perfTail(path string, n int64) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err == nil && st.Size() > n {
		_, _ = f.Seek(-n, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	return strings.TrimSpace(string(b))
}

func perfWaitHealthy(ctx context.Context, url string, exited <-chan struct{}) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return errPerfExited
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		resp, err := http.Get(url) //nolint:gosec,noctx // a local health probe of the process this tool started
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
	}
	return errors.New("the server was not healthy within 60 s")
}

// perfTableScans is seq_scan and idx_scan of every user table.
func perfTableScans(ctx context.Context, pool *pgxpool.Pool) (map[string][2]int64, error) {
	rows, err := pool.Query(ctx, "SELECT relname, coalesce(seq_scan, 0), coalesce(idx_scan, 0) FROM pg_stat_user_tables")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]int64{}
	for rows.Next() {
		var n string
		var s, i int64
		if err := rows.Scan(&n, &s, &i); err != nil {
			return nil, err
		}
		out[n] = [2]int64{s, i}
	}
	return out, rows.Err()
}

// perfClockTicks is USER_HZ, the unit of utime and stime in /proc/<pid>/stat (100 on Linux on x86 and arm).
const perfClockTicks = 100

// perfProcCPU is the user + system CPU seconds of process pid so far.
func perfProcCPU(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	return perfParseProcStat(string(raw))
}

// perfParseProcStat reads utime + stime of a /proc/<pid>/stat line, in seconds.
func perfParseProcStat(line string) (float64, error) {
	i := strings.LastIndexByte(line, ')') // the command name may hold spaces and parentheses
	if i < 0 {
		return 0, errors.New("/proc stat: no command name")
	}
	f := strings.Fields(line[i+1:])
	if len(f) < 13 {
		return 0, errors.New("/proc stat: too few fields")
	}
	u, err1 := strconv.ParseFloat(f[11], 64) // field 14, utime
	s, err2 := strconv.ParseFloat(f[12], 64) // field 15, stime
	if err := errors.Join(err1, err2); err != nil {
		return 0, fmt.Errorf("/proc stat: %w", err)
	}
	return (u + s) / perfClockTicks, nil
}

// perfProcRSS is the resident memory of process pid in MiB.
func perfProcRSS(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "VmRSS:" {
			kb, err := strconv.ParseFloat(f[1], 64)
			return kb / 1024, err
		}
	}
	return 0, errors.New("/proc status: no VmRSS")
}

// perfRedisStats reads keyspace_hits and keyspace_misses of INFO stats.
func perfRedisStats(info string) (hits, misses int64, err error) {
	found := 0
	for _, l := range strings.Split(info, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok {
			continue
		}
		switch k {
		case "keyspace_hits":
			hits, err = strconv.ParseInt(v, 10, 64)
			found++
		case "keyspace_misses":
			misses, err = strconv.ParseInt(v, 10, 64)
			found++
		}
		if err != nil {
			return 0, 0, fmt.Errorf("INFO stats %s: %w", k, err)
		}
	}
	if found != 2 {
		return 0, 0, errors.New("INFO stats: no keyspace_hits or keyspace_misses")
	}
	return hits, misses, nil
}

// perfMissing collects the reasons of fields that some run could not read.
func perfMissing(sides ...*perfSide) map[string]string {
	out := map[string]string{}
	for _, s := range sides {
		for _, r := range s.Res {
			for f, why := range r.Missing {
				if _, ok := out[f]; !ok {
					out[f] = why
				}
			}
		}
	}
	return out
}

// perfCompareColumns are the columns of the route table (TestNfrPerf_CompareTableColumns).
var perfCompareColumns = []string{"route", "build", "offered QPS", "achieved QPS", "requests", "measured s", "dropped",
	"error rate", "errors by status", "P50 ms", "P95 ms", "P99 ms", "max ms", "db_queries / request", "db_ms share of latency"}

// perfRouteNames are the routes measured on either side, sorted, "all" last.
func perfRouteNames(sides ...*perfSide) []string {
	seen := map[string]bool{}
	for _, s := range sides {
		for _, run := range s.Routes {
			for _, st := range run {
				if st.Name != "all" {
					seen[st.Name] = true
				}
			}
		}
	}
	names := make([]string, 0, len(seen)+1)
	for n := range seen {
		names = append(names, n)
	}
	slices.Sort(names)
	return append(names, "all")
}

// perfRouteRuns is route's stat in each run of side (a run without the route is left out).
func perfRouteRuns(s *perfSide, route string) []perfStat {
	var out []perfStat
	for _, run := range s.Routes {
		for _, st := range run {
			if st.Name == route {
				out = append(out, st)
			}
		}
	}
	return out
}

// perfMedianOf is the median of f over stats.
func perfMedianOf(stats []perfStat, f func(perfStat) float64) float64 {
	v := make([]float64, len(stats))
	for i, s := range stats {
		v[i] = f(s)
	}
	return perfkit.Median(v)
}

// perfDBFields prints the two request-log fields of route over all runs, or "not collected".
func perfDBFields(s *perfSide, route string) (string, string) {
	var lines, dbLines int
	var q, ms, lat float64
	for _, l := range s.Logs {
		for id := range l.Lines {
			if route != "all" && id != route {
				continue
			}
			lines += l.Lines[id]
			dbLines += l.DBLines[id]
			q += l.DBQueries[id]
			ms += l.DBMs[id]
			lat += l.Latency[id]
		}
	}
	switch {
	case lines == 0:
		return "not collected: no request lines in the server log", "—"
	case dbLines == 0:
		return "not collected: the request log has no db_queries (a build from before CI-O-007)", "—"
	}
	// latency_ms is whole milliseconds in the request log (truncated): on a fast route the share would be wrong
	share := "not collected: latency_ms is whole ms in the request log, too coarse under 5 ms a request"
	if mean := lat / float64(dbLines); mean >= 5 {
		share = fmt.Sprintf("%.0f %% (latency_ms truncated to whole ms)", 100*ms/lat)
	}
	return fmt.Sprintf("%.1f", q/float64(dbLines)), share
}

// perfRouteVals are the numbers of one route on one side that get a difference row.
type perfRouteVals struct {
	ok                           bool
	qps, rate, p50, p95, p99, mx float64
}

// perfDelta prints after − before and its share of before.
func perfDelta(before, after float64) string {
	if before == 0 {
		return fmt.Sprintf("%+.2f", after-before)
	}
	return fmt.Sprintf("%+.2f (%+.0f %%)", after-before, 100*(after-before)/before)
}

// formatPerfCompare prints the route table (before, after and their difference per route) and the resource lines.
func formatPerfCompare(before, after *perfSide, qps float64, seconds int) string {
	var b strings.Builder
	b.WriteString("| " + strings.Join(perfCompareColumns, " | ") + " |\n")
	b.WriteString("|" + strings.Repeat("---|", len(perfCompareColumns)) + "\n")
	dash := strings.Repeat(" — |", len(perfCompareColumns)-2)
	for _, route := range perfRouteNames(before, after) {
		var vals [2]perfRouteVals
		for i, s := range []*perfSide{before, after} {
			st := perfRouteRuns(s, route)
			if len(st) == 0 {
				fmt.Fprintf(&b, "| %s | %s |%s\n", route, s.Name, dash)
				continue
			}
			var reqs, errs int
			by := map[int]int{}
			for _, x := range st {
				reqs += x.Count
				errs += x.Errors
				for k, v := range x.ByStatus {
					by[k] += v
				}
			}
			all := perfStat{ByStatus: by}
			offered, measured, dropped := "—", "—", "—"
			if route == "all" { // the rate, the window and the dropped requests belong to the whole run
				offered = fmt.Sprintf("%g", qps)
				secs := make([]float64, len(s.Elapsed))
				for j, e := range s.Elapsed {
					secs[j] = e.Seconds()
				}
				measured = fmt.Sprintf("%.1f", perfkit.Median(secs))
				n := 0
				for _, d := range s.Dropped {
					n += d
				}
				dropped = strconv.Itoa(n)
			}
			q, share := perfDBFields(s, route)
			v := perfRouteVals{ok: true, qps: perfMedianOf(st, func(x perfStat) float64 { return x.QPS }),
				p50: perfMedianOf(st, func(x perfStat) float64 { return x.P50 }),
				p95: perfMedianOf(st, func(x perfStat) float64 { return x.P95 }),
				p99: perfMedianOf(st, func(x perfStat) float64 { return x.P99 }),
				mx:  perfMedianOf(st, func(x perfStat) float64 { return x.Max })}
			if reqs > 0 {
				v.rate = float64(errs) / float64(reqs)
			}
			vals[i] = v
			fmt.Fprintf(&b, "| %s | %s | %s | %.1f | %d | %s | %s | %.2f %% | %s | %s | %s | %s | %s | %s | %s |\n",
				route, s.Name, offered, v.qps, reqs, measured, dropped, 100*v.rate, all.Statuses(),
				perfkit.Ms(v.p50), perfkit.Ms(v.p95), perfkit.Ms(v.p99), perfkit.Ms(v.mx), q, share)
		}
		if vals[0].ok && vals[1].ok {
			x, y := vals[0], vals[1]
			fmt.Fprintf(&b, "| %s | after − before | — | %s | — | — | — | %+.2f pp | — | %s | %s | %s | %s | — | — |\n",
				route, perfDelta(x.qps, y.qps), 100*(y.rate-x.rate), perfDelta(x.p50, y.p50), perfDelta(x.p95, y.p95),
				perfDelta(x.p99, y.p99), perfDelta(x.mx, y.mx))
		}
	}
	fmt.Fprintf(&b, "\nP50…max and achieved QPS are the median of the runs; requests, dropped requests and errors the sum over "+
		"the runs; measured seconds the median (asked: %d s per run). The request log's latency_ms is truncated to whole ms.\n\n", seconds)
	b.WriteString("| resource (median of the runs) | before | after |\n|---|---|---|\n")
	res := func(s *perfSide, f func(perfResources) float64, format string) string {
		if len(s.Res) == 0 {
			return "—"
		}
		v := make([]float64, len(s.Res))
		for i, r := range s.Res {
			v[i] = f(r)
		}
		return fmt.Sprintf(format, perfkit.Median(v))
	}
	for _, row := range []struct {
		name, format string
		field        string // the Missing key that blanks the row
		f            func(perfResources) float64
	}{
		{"server CPU, cores (CPU s per measured s)", "%.2f", "server CPU", func(r perfResources) float64 { return r.CPUCores }},
		{"server memory, MiB (max RSS)", "%.0f", "server memory", func(r perfResources) float64 { return r.RSSMiB }},
		{"PostgreSQL connections active (max of 1 s samples)", "%.0f", "PostgreSQL connections", func(r perfResources) float64 { return float64(r.PGActive) }},
		{"… idle in a transaction (max)", "%.0f", "PostgreSQL connections", func(r perfResources) float64 { return float64(r.PGIdleInTx) }},
		{"… waiting on a lock (max)", "%.0f", "PostgreSQL connections", func(r perfResources) float64 { return float64(r.PGLockWait) }},
		{"Redis keyspace_hits (difference; the whole shared Redis)", "%.0f", "Redis keyspace_hits, keyspace_misses", func(r perfResources) float64 { return float64(r.RedisHits) }},
		{"Redis keyspace_misses (difference; the whole shared Redis)", "%.0f", "Redis keyspace_hits, keyspace_misses", func(r perfResources) float64 { return float64(r.RedisMisses) }},
		{"outbox rows pending at the end (at the start)", "", "outbox pending", nil},
	} {
		cells := [2]string{}
		for i, s := range []*perfSide{before, after} {
			missing := ""
			for _, r := range s.Res {
				if why, ok := r.Missing[row.field]; ok && row.field != "" {
					missing = why
				}
			}
			switch {
			case missing != "":
				cells[i] = "not collected: " + missing
			case row.f == nil:
				cells[i] = res(s, func(r perfResources) float64 { return float64(r.OutboxAfter) }, "%.0f") +
					" (" + res(s, func(r perfResources) float64 { return float64(r.OutboxBefore) }, "%.0f") + ")"
			default:
				cells[i] = res(s, row.f, row.format)
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", row.name, cells[0], cells[1])
	}
	b.WriteString("\nseq_scan / idx_scan over the run (summed over the runs; tables with a change):\n\n")
	for _, s := range []*perfSide{before, after} {
		sum := map[string][2]int64{}
		for _, r := range s.Res {
			for t, v := range r.Scans {
				sum[t] = [2]int64{sum[t][0] + v[0], sum[t][1] + v[1]}
			}
		}
		names := make([]string, 0, len(sum))
		for t := range sum {
			names = append(names, t)
		}
		slices.SortFunc(names, func(a, c string) int {
			return int((sum[c][0] + sum[c][1]) - (sum[a][0] + sum[a][1]))
		})
		parts := make([]string, 0, len(names))
		for _, t := range names {
			parts = append(parts, fmt.Sprintf("%s %d / %d", t, sum[t][0], sum[t][1]))
		}
		if len(parts) == 0 {
			parts = []string{"none recorded"}
		}
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, strings.Join(parts, ", "))
	}
	return b.String()
}

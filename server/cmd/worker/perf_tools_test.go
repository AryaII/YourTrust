package main

// Unit tests of the NFR-PERF measurement tools (CI-O-006): what can be wrong without anybody noticing. The commands
// themselves are development tools and do not run in CI. perf-queries has its own tests in
// server/tools/perfqueries, the shared helpers in server/tools/perfkit.

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNfrPerf_PercentileIsNearestRank(t *testing.T) {
	hundred := make([]float64, 100)
	for i := range hundred {
		hundred[i] = float64(i + 1)
	}
	assert.Equal(t, 50.0, percentile(hundred, 50))
	assert.Equal(t, 95.0, percentile(hundred, 95))
	assert.Equal(t, 99.0, percentile(hundred, 99), "0.99×100 is exactly rank 99, not 100")
	assert.Equal(t, 100.0, percentile(hundred, 100))
	assert.Equal(t, 1.0, percentile(hundred, 0), "rank at least 1")
	thousand := make([]float64, 1000)
	for i := range thousand {
		thousand[i] = float64(i + 1)
	}
	assert.Equal(t, 990.0, percentile(thousand, 99))
	assert.Equal(t, 3.0, percentile([]float64{1, 2, 3}, 99), "few samples: the P99 is the max")
	assert.Equal(t, 2.0, percentile([]float64{1, 2, 3}, 50))
	assert.Equal(t, 7.0, percentile([]float64{7}, 95))
	assert.Equal(t, 0.0, percentile(nil, 99))
}

func TestNfrPerf_StatsByRoute(t *testing.T) {
	samples := []perfSample{
		{route: "getClaim", variant: "getClaim/guest", status: 200, ms: 10},
		{route: "getClaim", variant: "getClaim/user", status: 200, ms: 30},
		{route: "getClaim", variant: "getClaim/user", status: 503, ms: 20},
		{route: "castVote", variant: "castVote/like", status: 201, ms: 40},
		{route: "castVote", variant: "castVote/like", status: 429, ms: 5},
		{route: "castVote", variant: "castVote/like", status: 429, ms: 6},
		{route: "castVote", variant: "castVote/like", status: -1, ms: 10000},
	}
	st := perfStats(samples, 2*time.Second, func(s perfSample) string { return s.route })
	require.Len(t, st, 3)
	assert.Equal(t, []string{"castVote", "getClaim", "all"}, []string{st[0].Name, st[1].Name, st[2].Name}, "sorted, all last")
	vote, claim, all := st[0], st[1], st[2]
	assert.Equal(t, 4, vote.Count)
	assert.Equal(t, 3, vote.Errors)
	assert.Equal(t, map[int]int{429: 2, -1: 1}, vote.ByStatus)
	assert.Equal(t, "no answer×1 429×2", vote.Statuses())
	assert.Equal(t, 1.5, vote.QPS, "answered requests per second: the request without an answer is not achieved")
	assert.Equal(t, 0.75, vote.ErrorRate())
	assert.Equal(t, 10000.0, vote.Max)
	assert.Equal(t, 20.0, claim.P50)
	assert.Equal(t, 30.0, claim.P99)
	assert.Equal(t, "503×1", claim.Statuses())
	assert.Equal(t, 7, all.Count)
	assert.Equal(t, 4, all.Errors)
	assert.Equal(t, "-", perfStat{}.Statuses())
	assert.Equal(t, 0.0, perfStat{}.ErrorRate())
}

func TestNfrPerf_RefusedOnDifferentMigrations(t *testing.T) {
	names := []string{"db/migrations/0001_init.up.sql", "db/migrations/0001_init.down.sql",
		"db/migrations/0018_arbitrations_requested_by_index.up.sql", "db/migrations/0019_next.down.sql", "README.md", ""}
	assert.Equal(t, 18, perfMigrationVersion(names), "the highest up file; a down file alone does not count")
	assert.Equal(t, 0, perfMigrationVersion(nil))

	assert.NoError(t, checkPerfMigrations("abc", 18, 18, 18))
	err := checkPerfMigrations("abc123", 17, 18, 18)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused")
	assert.Contains(t, err.Error(), "0017")
	assert.Contains(t, err.Error(), "0018", "both versions are named")
	err = checkPerfMigrations("abc123", 18, 18, 17)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "make migrate", "a database on another version is refused too")
}

// cells splits a Markdown table line into its cells.
func cells(line string) []string {
	line = strings.TrimSpace(line)
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func TestNfrPerf_CompareTableColumns(t *testing.T) {
	mk := func(name string, p99 float64, logs perfLogStats) *perfSide {
		s := &perfSide{Name: name}
		for range 3 {
			s.Routes = append(s.Routes, []perfStat{
				{Name: "getClaim", Count: 100, Errors: 1, ByStatus: map[int]int{503: 1}, QPS: 50, P50: 2, P95: 5, P99: p99, Max: 40},
				{Name: "all", Count: 100, Errors: 1, ByStatus: map[int]int{503: 1}, QPS: 50, P50: 2, P95: 5, P99: p99, Max: 40},
			})
			s.Res = append(s.Res, perfResources{CPUCores: 0.5, RSSMiB: 80, PGActive: 3, OutboxBefore: 2, OutboxAfter: 7,
				Missing: map[string]string{"Redis keyspace_hits, keyspace_misses": "NOPERM"}})
			s.Logs = append(s.Logs, logs)
			s.Elapsed = append(s.Elapsed, 30*time.Second)
			s.Dropped = append(s.Dropped, 2)
		}
		s.Elapsed[2] = 31 * time.Second
		return s
	}
	noDB := perfLogStats{Lines: map[string]int{"getClaim": 100}}
	withDB := perfLogStats{Lines: map[string]int{"getClaim": 100}, DBLines: map[string]int{"getClaim": 100},
		DBQueries: map[string]float64{"getClaim": 400}, DBMs: map[string]float64{"getClaim": 250}, Latency: map[string]float64{"getClaim": 1000}}
	out := formatPerfCompare(mk("before", 20, noDB), mk("after", 10, withDB), 50, 30)
	lines := strings.Split(out, "\n")
	assert.Equal(t, perfCompareColumns, cells(lines[0]))
	for _, l := range lines[2:8] {
		require.Len(t, cells(l), len(perfCompareColumns), l)
	}
	before, after, delta := cells(lines[2]), cells(lines[3]), cells(lines[4])
	assert.Equal(t, []string{"getClaim", "before", "—", "50.0", "300", "—", "—", "1.00 %", "503×3", "2.00", "5.00", "20.00", "40.00"},
		before[:13], "requests and errors summed over 3 runs, latencies the median")
	assert.Contains(t, before[13], "not collected", "a build without db_queries says so")
	assert.Equal(t, []string{"4.0", "25 % (latency_ms truncated to whole ms)"}, after[13:], "mean db_queries, db_ms share of latency_ms")
	assert.Equal(t, []string{"getClaim", "after − before", "—", "+0.00 (+0 %)", "—", "—", "—", "+0.00 pp", "—",
		"+0.00 (+0 %)", "+0.00 (+0 %)", "-10.00 (-50 %)", "+0.00 (+0 %)", "—", "—"}, delta, "a difference for every route field")
	all := cells(lines[5])
	assert.Equal(t, []string{"50", "50.0", "300", "30.0", "6"}, all[2:7], "offered rate, measured seconds (median) and dropped (sum) on the all row")

	fast := perfLogStats{Lines: map[string]int{"getClaim": 100}, DBLines: map[string]int{"getClaim": 100},
		DBQueries: map[string]float64{"getClaim": 100}, DBMs: map[string]float64{"getClaim": 150}, Latency: map[string]float64{"getClaim": 100}}
	_, share := perfDBFields(mk("after", 10, fast), "getClaim")
	assert.Contains(t, share, "not collected: latency_ms is whole ms", "1 ms of truncated latency cannot carry 1.5 ms of database time")
	assert.Contains(t, out, "| server CPU, cores (CPU s per measured s) | 0.50 | 0.50 |")
	assert.Contains(t, out, "| Redis keyspace_hits (difference; the whole shared Redis) | not collected: NOPERM |")
	assert.Contains(t, out, "| outbox rows pending at the end (at the start) | 7 (2) | 7 (2) |")
}

func TestNfrPerf_ReadServerLog(t *testing.T) {
	cfg := perfConfig{Routes: map[string]perfRoute{
		"getClaim": {Method: http.MethodGet, Path: "/api/v1/claims/{claim_id}"},
		"castVote": {Method: http.MethodPost, Path: "/api/v1/claims/{claim_id}/votes"},
		"listHot":  {Method: http.MethodGet, Path: "/api/v1/claims/hot"},
	}}
	routes := perfLogRoutes(cfg)
	assert.Equal(t, "getClaim", routes["GET /api/v1/claims/:claim_id"], "gin's template")
	from := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	log := strings.Join([]string{
		`{"ts":"2026-12-29T09:59:59Z","msg":"http request","route":"/api/v1/claims/:claim_id","method":"GET","latency_ms":9,"db_queries":9,"db_ms":9}`,
		`{"ts":"2026-12-29T10:00:01Z","msg":"http request","route":"/api/v1/claims/:claim_id","method":"GET","latency_ms":10,"db_queries":3,"db_ms":4}`,
		`{"ts":"2026-12-29T10:00:02Z","msg":"http request","route":"/api/v1/claims/:claim_id","method":"GET","latency_ms":20,"db_queries":5,"db_ms":6}`,
		`{"ts":"2026-12-29T10:00:02Z","msg":"http request","route":"/api/v1/claims/:claim_id/votes","method":"POST","latency_ms":20}`,
		`{"ts":"2026-12-29T10:00:03Z","msg":"something else","route":"/api/v1/claims/:claim_id","method":"GET"}`,
		`not json`,
		`{"ts":"2026-12-29T10:00:31Z","msg":"http request","route":"/api/v1/claims/:claim_id","method":"GET","latency_ms":1,"db_queries":1,"db_ms":1}`,
	}, "\n")
	st, err := readPerfLog(strings.NewReader(log), routes, from, from.Add(30*time.Second))
	require.NoError(t, err)
	assert.Equal(t, 2, st.Lines["getClaim"], "only the measured window")
	assert.Equal(t, 8.0, st.DBQueries["getClaim"])
	assert.Equal(t, 10.0, st.DBMs["getClaim"])
	assert.Equal(t, 30.0, st.Latency["getClaim"])
	assert.Equal(t, 1, st.Lines["castVote"])
	assert.Equal(t, 0, st.DBLines["castVote"], "a line without the fields is counted, not averaged")
}

func TestNfrPerf_ProcAndRedisReadings(t *testing.T) {
	cpu, err := perfParseProcStat("4242 (api server) S 1 4242 4242 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 12 0 1000 0 0")
	require.NoError(t, err)
	assert.Equal(t, 3.0, cpu, "utime 250 + stime 50 ticks at 100 per second")
	_, err = perfParseProcStat("garbage")
	assert.Error(t, err)

	h, m, err := perfRedisStats("# Stats\r\ntotal_connections_received:5\r\nkeyspace_hits:120\r\nkeyspace_misses:7\r\n")
	require.NoError(t, err)
	assert.Equal(t, [2]int64{120, 7}, [2]int64{h, m})
	_, _, err = perfRedisStats("# Stats\r\n")
	assert.Error(t, err)
}

func TestNfrPerf_DriverBuildsEveryVariant(t *testing.T) {
	cfg := loadPerfConfig(t)
	seed := perfSeedFile{Authors: 1, Host: "perf.example.test", DomainHash: "h", SearchTerms: []string{"疫苗"},
		Users:  []perfUser{{ID: "author", Token: "ta"}, {ID: "voter", Token: "tv"}},
		Claims: []perfClaim{{ID: "01JCLAIM", Title: "t", Topic: "t", URL: "https://perf.example.test/news/1"}}}
	d := newPerfDriver(cfg, seed, "http://127.0.0.1:1/", 1)
	for _, v := range perfVariants {
		route, method, u, _, token, key := d.build(v)
		r := cfg.Routes[route]
		assert.Equal(t, r.Method, method, v)
		assert.True(t, strings.HasPrefix(u, "http://127.0.0.1:1/api/v1/"), "%s: %s", v, u)
		assert.NotContains(t, u, "{", "%s: every path parameter is filled", v)
		if r.Kind == "write" {
			assert.Equal(t, "tv", token, "%s: a write is a voter's, never the author's", v)
			assert.NotEmpty(t, key, "%s: a write sends an Idempotency-Key", v)
		}
	}
}

func TestNfrPerf_CompareMix(t *testing.T) {
	cfg := loadPerfConfig(t)
	mix, err := perfMix(cfg, "s1_read", nil)
	require.NoError(t, err)
	assert.Equal(t, cfg.Scenarios["s1_read"].Mix, mix, "no ROUTES: the scenario's mix")
	mix, err = perfMix(cfg, "s1_read", []string{"getClaim/user", "lookupClaims"})
	require.NoError(t, err)
	var names []string
	for _, e := range mix {
		names = append(names, e.name())
	}
	assert.Equal(t, []string{"getClaim/user", "lookupClaims/hit", "lookupClaims/miss"}, names)
	mix, err = perfMix(cfg, "s1_read", []string{"castVote"})
	require.NoError(t, err)
	assert.Len(t, mix, 2, "s3_hot_vote's entry is not added a second time")
	_, err = perfMix(cfg, "s1_read", []string{"nope"})
	assert.Error(t, err)
	_, err = perfMix(cfg, "s9", nil)
	assert.Error(t, err)
	for _, e := range mix {
		assert.Contains(t, perfVariants, e.name(), "the driver builds every variant of the mix")
	}
	// the report-only scenarios (S6, S7, S8) never lend their weights to a ROUTES comparison
	mix, err = perfMix(cfg, "s1_read", []string{"castVote", "createComment", "getHotClaims"})
	require.NoError(t, err)
	want := map[string]float64{}
	for _, n := range []string{"s1_read", "s2_write"} {
		for _, e := range cfg.Scenarios[n].Mix {
			want[e.name()] = e.Weight
		}
	}
	for _, e := range mix {
		assert.Equal(t, want[e.name()], e.Weight, "%s: the weight of S1 or S2", e.name())
	}
	// the skip itself: a route that only a report-only scenario has is not found (with the skip removed it would be)
	cfg.Scenarios["s0_report"] = perfScenario{ReportOnly: true, Mix: []perfMixEntry{{Route: "getHotClaims", Variant: "report", Weight: 99}}}
	_, err = perfMix(cfg, "s1_read", []string{"getHotClaims/report"})
	assert.Error(t, err, "a report-only scenario's entry is never collected, even when its name sorts first")
	mix, err = perfMix(cfg, "s1_read", []string{"getHotClaims"})
	require.NoError(t, err)
	require.Len(t, mix, 1)
	assert.Equal(t, "getHotClaims/guest", mix[0].name(), "S1's entry, not s0_report's")
}

// TestNfrPerf_K6HelpersWithoutK6 runs the node checks of the k6 scripts' k6-free parts (the end-of-run summary,
// S3's plan and count verdict, CI-O-009 (2), S1's claim pick and cache line, CI-D-021, and the timeline, probe and
// text of the report-only S6, S7, S8, CI-O-016), so CI runs them; skipped where node is not installed.
func TestNfrPerf_K6HelpersWithoutK6(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	for _, check := range []string{"summary_check.mjs", "s3_counts_check.mjs", "s1_cache_check.mjs", "observe_check.mjs"} {
		out, err := exec.Command(node, filepath.Join("..", "..", "..", "perf", check)).CombinedOutput()
		require.NoError(t, err, "%s:\n%s", check, out)
		assert.Contains(t, string(out), "all checks passed", check)
	}
}

// TestNfrPerf_CacheHitRateReport checks perf/cache_stats.sh, which `make perf` runs before and after each scenario
// (CI-O-009 (1)): the counters read from an INFO stats answer, the difference over the run and the rate, and that
// a missing or reset counter is "not collected", never a wrong rate.
func TestNfrPerf_CacheHitRateReport(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	script := filepath.Join("..", "..", "..", "perf", "cache_stats.sh")
	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bash, append([]string{script}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	info := "# Stats\r\ntotal_connections_received:42\r\nkeyspace_hits:1200\r\nkeyspace_misses:34\r\nevicted_keys:0\r\n"
	assert.Equal(t, "1200 34", run(info, "parse"), "redis-cli answers with CRLF line ends")
	assert.Equal(t, "unavailable no keyspace_hits/keyspace_misses in the INFO stats answer",
		run("NOPERM this user has no permissions to run the 'info' command\n", "parse"))

	assert.Equal(t, "cache (s1_read, whole Redis instance, report only): hits 1900, misses 100, hit rate 95.00 % (architecture 13.3: S1 above 90 %)",
		run("", "report", "s1_read", "10 5", "1910 105"), "the run's difference, not the totals")
	assert.Contains(t, run("", "report", "s1_read", "0 0", "2 1"), "hit rate 66.67 %")
	assert.Contains(t, run("", "report", "s3_hot_vote", "7 7", "7 7"), "hits 0, misses 0, hit rate -", "no lookup: no rate, no division by zero")
	assert.Equal(t, "cache (s2_write, whole Redis instance, report only): not collected: redis-cli INFO stats failed: x",
		run("", "report", "s2_write", "10 5", "unavailable redis-cli INFO stats failed: x"))
	assert.Contains(t, run("", "report", "s2_write", "unavailable no counters", "10 5"), "not collected: no counters")
	assert.Contains(t, run("", "report", "s1_read", "100 50", "3 1"), "not collected: the counters went down")
	assert.Contains(t, run("", "report", "s1_read", "", "1 2"), "not collected: no reading", "an empty reading never fails make perf")
	assert.Contains(t, run("", "report", "s1_read", "1 2", ""), "not collected: no reading")
}

// TestNfrPerf_OutboxDrainReport checks perf/outbox_pending.sh, which `make perf-fault` runs before and after S7
// (architecture 13.3 S7: the outbox catches up by itself): the line for a drained and an undrained outbox, and that an
// unreadable count is "not collected" without waiting and without failing the make target.
func TestNfrPerf_OutboxDrainReport(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	script := filepath.Join("..", "..", "..", "perf", "outbox_pending.sh")
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bash, append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	assert.Equal(t, "outbox (report only): pending before the run 3, at the end of the load 14400, back to 3 or fewer after 35 s",
		run(nil, "line", "3", "14400", "35", "yes"))
	assert.Equal(t, "outbox (report only): pending before the run 0, at the end of the load 900, still above 0 after 180 s",
		run(nil, "line", "0", "900", "180", "no"))
	assert.Equal(t, "outbox (report only): not collected: psql failed: x", run(nil, "drain", "unavailable psql failed: x", "180"))
	start := time.Now()
	// COMPOSE=false: the count after the run cannot be read either; reported at once, no polling
	assert.Contains(t, run([]string{"COMPOSE=false"}, "drain", "5", "180"), "outbox (report only): not collected: psql failed")
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Contains(t, run([]string{"COMPOSE=false"}, "read"), "unavailable psql failed", "read exits 0 without Docker")
}

package main

// Unit tests of the NFR-PERF measurement tools (CI-O-006): what can be wrong without anybody noticing. The commands
// themselves (perf-queries, perf-compare) are development tools and do not run in CI.

import (
	"net/http"
	"os"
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

func TestNfrPerf_Median(t *testing.T) {
	assert.Equal(t, 2.0, median([]float64{3, 1, 2}), "odd: the middle value of the sorted values")
	assert.Equal(t, 2.5, median([]float64{4, 1, 3, 2}), "even: the mean of the two middle values")
	assert.Equal(t, 5.0, median([]float64{5}))
	assert.Equal(t, 0.0, median(nil))
	v := []float64{3, 1, 2}
	median(v)
	assert.Equal(t, []float64{3, 1, 2}, v, "the caller's slice is not sorted in place")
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

// explainJSON are EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) outputs of PostgreSQL 16, cut to the keys the tool reads.
const (
	explainIndex = `[{"Plan": {"Node Type": "Limit", "Actual Rows": 4, "Actual Loops": 1, "Shared Hit Blocks": 11,
	  "Shared Read Blocks": 2, "Plans": [{"Node Type": "Index Scan", "Relation Name": "bounties",
	  "Index Name": "idx_bounties_taker", "Actual Rows": 4, "Actual Loops": 1, "Rows Removed by Filter": 1,
	  "Shared Hit Blocks": 11, "Shared Read Blocks": 2}]}, "Planning Time": 0.1, "Execution Time": 0.083}]`
	explainSeq = `[{"Plan": {"Node Type": "Aggregate", "Actual Rows": 1, "Actual Loops": 1, "Shared Hit Blocks": 700,
	  "Shared Read Blocks": 47, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "notifications",
	  "Actual Rows": 10, "Actual Loops": 1, "Rows Removed by Filter": 49990}]}, "Execution Time": 5.84}]`
	explainBitmap = `[{"Plan": {"Node Type": "Bitmap Heap Scan", "Relation Name": "arbitrations", "Actual Rows": 2,
	  "Actual Loops": 1, "Rows Removed by Index Recheck": 1, "Shared Hit Blocks": 10, "Plans": [
	  {"Node Type": "BitmapOr", "Actual Rows": 0, "Actual Loops": 1, "Plans": [
	    {"Node Type": "Bitmap Index Scan", "Index Name": "idx_arbitrations_requested_by", "Actual Rows": 2, "Actual Loops": 1},
	    {"Node Type": "Bitmap Index Scan", "Index Name": "arbitrations_bounty_id_key", "Actual Rows": 1, "Actual Loops": 1}]},
	  {"Node Type": "Seq Scan", "Relation Name": "arbitration_statements", "Actual Rows": 0, "Actual Loops": 0}]},
	  "Execution Time": 0.05}]`
)

func TestNfrPerf_ReadPlan(t *testing.T) {
	p, err := readPerfPlan([]byte(explainIndex))
	require.NoError(t, err)
	assert.Equal(t, "Limit › Index Scan idx_bounties_taker (bounties)", p.Summary)
	assert.Equal(t, int64(5), p.RowsRead, "rows produced plus rows removed by the filter")
	assert.Equal(t, int64(4), p.RowsReturned)
	assert.Equal(t, int64(13), p.Buffers, "shared hit + read of the root")
	assert.Equal(t, 0.083, p.ExecMs)
	assert.Equal(t, []string{"bounties"}, p.Relations)

	p, err = readPerfPlan([]byte(explainSeq))
	require.NoError(t, err)
	assert.Equal(t, "Aggregate › Seq Scan (notifications)", p.Summary)
	assert.Equal(t, int64(50000), p.RowsRead)
	assert.Equal(t, int64(747), p.Buffers)

	p, err = readPerfPlan([]byte(explainBitmap))
	require.NoError(t, err)
	assert.Equal(t, "Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + "+
		"Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) [never executed]", p.Summary,
		"a scan at the root is not repeated; a node that never ran is marked")
	assert.Equal(t, int64(3), p.RowsRead, "the bitmap index scans' entries are not counted again")
	assert.Equal(t, []string{"arbitration_statements", "arbitrations"}, p.Relations)

	for _, bad := range []string{`not json`, `[]`, `[{"Plan": {"Node Type": "Result"}}]`, `[{"Plan": {}, "Execution Time": 1}]`} {
		_, err := readPerfPlan([]byte(bad))
		assert.Error(t, err, bad)
	}
}

func TestNfrPerf_ParseScript(t *testing.T) {
	src := strings.Join([]string{
		"-- a comment",
		"BEGIN;",
		"INSERT INTO t SELECT g FROM generate_series(1, :'rows'::int) g;",
		"PREPARE q(int) AS",
		"  SELECT * FROM t WHERE id = $1;",
		"-- perf: after",
		`\echo ===== after`,
		"-- perf: query one",
		"EXECUTE q(1);",
		"-- perf:before",
		"DROP INDEX idx_t;",
		"-- perf: query one repeat=3",
		"EXECUTE q({i});",
		"-- perf: query two",
		"SELECT name FROM t WHERE name = :'who';",
		"ROLLBACK;",
	}, "\n")
	steps, err := parsePerfScript(src, map[string]string{"rows": "1000", "who": "O'Brien"})
	require.NoError(t, err)
	require.Len(t, steps, 6, "BEGIN and ROLLBACK are the tool's")
	assert.Equal(t, perfStep{Phase: "setup", SQL: "INSERT INTO t SELECT g FROM generate_series(1, '1000'::int) g", Repeat: 1, Line: 3}, steps[0])
	assert.Equal(t, "PREPARE q(int) AS\n  SELECT * FROM t WHERE id = $1", steps[1].SQL, "a statement runs until a line ends in ';'")
	assert.Equal(t, perfStep{Phase: "after", SQL: "EXECUTE q(1)", Query: "one", Repeat: 1, Line: 9}, steps[2])
	assert.Equal(t, perfStep{Phase: "before", SQL: "DROP INDEX idx_t", Repeat: 1, Line: 11}, steps[3])
	assert.Equal(t, perfStep{Phase: "before", SQL: "EXECUTE q({i})", Query: "one", Repeat: 3, Line: 13}, steps[4])
	assert.Equal(t, "SELECT name FROM t WHERE name = 'O''Brien'", steps[5].SQL, "a variable is a quoted literal")

	for name, bad := range map[string]string{
		"commit":            "-- perf: after\n-- perf: query a\nSELECT 1;\nCOMMIT;",
		"end":               "-- perf: after\n-- perf: query a\nSELECT 1;\nEND;",
		"query in setup":    "-- perf: query a\nSELECT 1;",
		"missing variable":  "-- perf: after\n-- perf: query a\nSELECT :'nope';",
		"meta-command":      "\\set x 1\n-- perf: after\n-- perf: query a\nSELECT 1;",
		"repeat without i":  "-- perf: after\n-- perf: query a repeat=5\nSELECT 1;",
		"no final ;":        "-- perf: after\n-- perf: query a\nSELECT 1",
		"twice in a phase":  "-- perf: after\n-- perf: query a\nSELECT 1;\n-- perf: query a\nSELECT 2;",
		"two after":         "-- perf: after\n-- perf: query a\nSELECT 1;\n-- perf: after",
		"nothing measured":  "-- perf: after\nSELECT 1;",
		"query no stmt":     "-- perf: after\n-- perf: query a",
		"query then query":  "-- perf: after\n-- perf: query a\n-- perf: query b\nSELECT 1;",
		"not explainable":   "-- perf: after\n-- perf: query a\nDROP INDEX x;",
		"measures rollback": "-- perf: after\n-- perf: query a\nROLLBACK;",
		"unknown marker":    "-- perf: during\n-- perf: query a\nSELECT 1;",
		"bad repeat":        "-- perf: after\n-- perf: query a repeat=0\nSELECT {i};",
	} {
		_, err := parsePerfScript(bad, nil)
		assert.Error(t, err, name)
	}
}

// TestNfrPerf_QueryScriptsParse: every measurement script in perf/queries/ has the shape perf-queries reads.
func TestNfrPerf_QueryScriptsParse(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join(perfDir, "queries", "*.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, scripts)
	for _, f := range scripts {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		steps, err := parsePerfScript(string(raw), map[string]string{"rows": "10000"})
		require.NoError(t, err, filepath.Base(f))
		phases := map[string]map[string]bool{}
		for _, s := range steps {
			if s.Query != "" {
				if phases[s.Query] == nil {
					phases[s.Query] = map[string]bool{}
				}
				phases[s.Query][s.Phase] = true
			}
		}
		for q, p := range phases {
			assert.True(t, p["before"] && p["after"], "%s: %s is measured before and after", filepath.Base(f), q)
		}
	}
}

func TestNfrPerf_RefusedOutsideDevAndCI(t *testing.T) {
	for _, env := range []string{"dev", "ci"} {
		assert.NoError(t, perfEnvAllowed("perf-queries", env), env)
	}
	for _, env := range []string{"", "prod", "production", "DEV", "dev ", "staging", "test"} {
		err := perfEnvAllowed("perf-compare", env)
		require.Error(t, err, "YT_ENV %q", env)
		assert.Contains(t, err.Error(), "refused")
	}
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

func TestNfrPerf_QueriesTableColumns(t *testing.T) {
	r := &perfQueryResult{Plan: perfPlan{Summary: "Seq Scan (t)", RowsRead: 1000, RowsReturned: 1},
		ExecMs: []float64{2, 4, 3}, RoundMs: []float64{5, 5, 6}, Buffers: []float64{100, 100, 100}, Statements: 1}
	a := &perfQueryResult{Plan: perfPlan{Summary: "Index Scan idx (t)", RowsRead: 1, RowsReturned: 1},
		ExecMs: []float64{0.1, 0.1, 0.1}, RoundMs: []float64{2, 2, 2}, Buffers: []float64{4, 4, 4}, Statements: 1}
	out := formatPerfQueryTable([]perfQueryRow{{Name: "q", Before: r, After: a}, {Name: "only_after", After: a}}, 20)
	lines := strings.Split(out, "\n")
	assert.Equal(t, perfQueryColumns, cells(lines[0]))
	assert.Equal(t, []string{"query", "field", "before", "after", "ratio (before ÷ after)"}, perfQueryColumns)
	rows := 0
	for _, l := range lines[2:] {
		if !strings.HasPrefix(l, "|") {
			continue
		}
		c := cells(l)
		require.Len(t, c, len(perfQueryColumns), l)
		assert.Equal(t, perfQueryFields[rows%len(perfQueryFields)], c[1], "the fields of §15 in their order")
		rows++
	}
	assert.Equal(t, 2*len(perfQueryFields), rows)
	assert.Contains(t, out, "| `q` | plan (node, index) | `Seq Scan (t)` | `Index Scan idx (t)` |")
	assert.Contains(t, out, "| time, ms (median, server) | 3.00 | 0.100 | 30.0× |", "medians and before ÷ after")
	assert.Contains(t, out, "| buffers, hit + read (median) | 100 | 4 | 25.0× |")
	assert.Contains(t, out, "| `only_after` | plan (node, index) | — | `Index Scan idx (t)` |  |", "a missing side is —")
	assert.Contains(t, out, "20 runs per statement")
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
		}
		return s
	}
	noDB := perfLogStats{Lines: map[string]int{"getClaim": 100}}
	withDB := perfLogStats{Lines: map[string]int{"getClaim": 100}, DBLines: map[string]int{"getClaim": 100},
		DBQueries: map[string]float64{"getClaim": 400}, DBMs: map[string]float64{"getClaim": 50}, Latency: map[string]float64{"getClaim": 200}}
	out := formatPerfCompare(mk("before", 20, noDB), mk("after", 10, withDB), 50, 30)
	lines := strings.Split(out, "\n")
	assert.Equal(t, perfCompareColumns, cells(lines[0]))
	for _, l := range lines[2:6] {
		require.Len(t, cells(l), len(perfCompareColumns), l)
	}
	before, after := cells(lines[2]), cells(lines[3])
	assert.Equal(t, []string{"getClaim", "before", "—", "50.0", "300", "1.00 %", "503×3", "2.00", "5.00", "20.00", "40.00"}, before[:11],
		"requests and errors summed over 3 runs, latencies the median")
	assert.Contains(t, before[11], "not collected", "a build without db_queries says so")
	assert.Equal(t, []string{"4.0", "25 %"}, after[11:], "mean db_queries, db_ms share of latency_ms")
	assert.Equal(t, "50", cells(lines[4])[2], "the offered rate is on the all row")
	assert.Contains(t, out, "getClaim P99 20.00 → 10.00 ms (-50 %)")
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
}

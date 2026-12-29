package main

// Unit tests of `make perf-queries` (CI-O-006): the script parser, the plan reader and the table.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// perfDir is the repository's perf/ folder (the tests run in server/tools/perfqueries).
var perfDir = filepath.Join("..", "..", "..", "perf")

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

	// a comment after the ';' ends the statement; a ';' inside quotes or a dollar-quoted body does not
	steps, err = parsePerfScript(strings.Join([]string{
		"CREATE FUNCTION pg_temp.f() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$;   -- a body with a ';'",
		"SAVEPOINT s; -- allowed",
		"ROLLBACK TO SAVEPOINT s;",
		"-- perf: before",
		"DROP INDEX i; -- 0018",
		"-- perf: query a       -- a marker with a comment of its own",
		"SELECT 'x;y' AS v, \"we;ird\" FROM t; -- note",
	}, "\n"), nil)
	require.NoError(t, err)
	require.Len(t, steps, 5)
	assert.Equal(t, "CREATE FUNCTION pg_temp.f() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$", steps[0].SQL)
	assert.Equal(t, "ROLLBACK TO SAVEPOINT s", steps[2].SQL, "a savepoint rollback keeps the transaction open")
	assert.Equal(t, perfStep{Phase: "before", SQL: "DROP INDEX i", Repeat: 1, Line: 5}, steps[3])
	assert.Equal(t, perfStep{Phase: "before", SQL: `SELECT 'x;y' AS v, "we;ird" FROM t`, Query: "a", Repeat: 1, Line: 7}, steps[4],
		"the marker after a commented ';' is still a marker")

	for name, bad := range map[string]string{
		"two statements":     "-- perf: after\n-- perf: query a\nSELECT 1; SELECT 2;",
		"semicolon mid-line": "-- perf: after\nDROP INDEX x; ANALYZE t\n;\n-- perf: query a\nSELECT 1;",
		"marker swallowed":   "-- perf: after\nDROP INDEX x\n-- perf: query a\nSELECT 1;",
		"abort":              "-- perf: after\nABORT;\n-- perf: query a\nSELECT 1;",
		"prepare tx":         "-- perf: after\nPREPARE TRANSACTION 'x';\n-- perf: query a\nSELECT 1;",
		"rollback prepared":  "-- perf: after\nROLLBACK PREPARED 'x';\n-- perf: query a\nSELECT 1;",
		"begin isolation":    "BEGIN ISOLATION LEVEL SERIALIZABLE;\n-- perf: after\n-- perf: query a\nSELECT 1;",
		"commit and chain":   "-- perf: after\n-- perf: query a\nSELECT 1;\nCOMMIT AND CHAIN;",
		"commit":             "-- perf: after\n-- perf: query a\nSELECT 1;\nCOMMIT;",
		"end":                "-- perf: after\n-- perf: query a\nSELECT 1;\nEND;",
		"query in setup":     "-- perf: query a\nSELECT 1;",
		"missing variable":   "-- perf: after\n-- perf: query a\nSELECT :'nope';",
		"meta-command":       "\\set x 1\n-- perf: after\n-- perf: query a\nSELECT 1;",
		"repeat without i":   "-- perf: after\n-- perf: query a repeat=5\nSELECT 1;",
		"no final ;":         "-- perf: after\n-- perf: query a\nSELECT 1",
		"twice in a phase":   "-- perf: after\n-- perf: query a\nSELECT 1;\n-- perf: query a\nSELECT 2;",
		"two after":          "-- perf: after\n-- perf: query a\nSELECT 1;\n-- perf: after",
		"nothing measured":   "-- perf: after\nSELECT 1;",
		"query no stmt":      "-- perf: after\n-- perf: query a",
		"query then query":   "-- perf: after\n-- perf: query a\n-- perf: query b\nSELECT 1;",
		"not explainable":    "-- perf: after\n-- perf: query a\nDROP INDEX x;",
		"measures rollback":  "-- perf: after\n-- perf: query a\nROLLBACK;",
		"unknown marker":     "-- perf: during\n-- perf: query a\nSELECT 1;",
		"bad repeat":         "-- perf: after\n-- perf: query a repeat=0\nSELECT {i};",
	} {
		_, err := parsePerfScript(bad, nil)
		assert.Error(t, err, name)
	}
}

// TestNfrPerf_QueryScriptsParse: every measurement script in perf/queries/ has the shape perf-queries reads, and so
// has the example of perf/README.md.
func TestNfrPerf_QueryScriptsParse(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join(perfDir, "README.md"))
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(readme), "```sql\n")
	require.True(t, ok, "perf/README.md has the example script")
	example, _, _ := strings.Cut(rest, "```")
	steps, err := parsePerfScript(example, map[string]string{"rows": "10"})
	require.NoError(t, err, "the README's example")
	var measured []string
	for _, s := range steps {
		if s.Query != "" {
			measured = append(measured, s.Phase+" "+s.Query)
		}
	}
	assert.Equal(t, []string{"after my_claims", "before my_claims", "before page"}, measured)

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

	changed := *a
	changed.PlanChanged = "from run 3: Seq Scan (t)"
	out = formatPerfQueryTable([]perfQueryRow{{Name: "g", Before: r, After: &changed}}, 20)
	assert.Contains(t, out, "| `Index Scan idx (t)` **plan changed** from run 3: Seq Scan (t) |", "a custom → generic switch is shown")
}

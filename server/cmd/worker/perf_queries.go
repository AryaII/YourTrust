package main

// Agent D (a3): `worker perf-queries` (`make perf-queries`), development only (docs/conventions.md §15, CI-O-006).
// It runs measurement scripts on the database of YT_TEST_PG_DSN and prints, for each measured statement, the query
// fields of §15 before and after a change: the plan node and the index it uses, rows read and returned, the median
// execution time, the median round trip, buffers, statements per request. Everything happens in one transaction per
// script that always ends in ROLLBACK: seed rows, a dropped index and anything else the script did come back.
//
// The script shape (perf/README.md, "Measurement scripts"): plain SQL, one statement per `;` at the end of a line,
// with marker comments, so that psql can still run the same file by hand:
//
//	-- perf: after                     the statements that follow measure the state with the change
//	-- perf: before                    the state without it; the plain statements after the marker (DROP INDEX …) run once
//	-- perf: query <name> [repeat=<n>] the next statement is measured; repeat=n sends it n times per run, with {i}
//	                                   replaced by 1..n (the per-row side of a batch)
//
// Statements before the first phase marker are the setup (seed rows, ANALYZE, PREPARE), run once. BEGIN and ROLLBACK
// are skipped (the tool owns the transaction), COMMIT is refused, `\echo` lines are ignored, other psql
// meta-commands are refused, and :'name' is replaced by the quoted value of -var name=value.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	cmdPerfQueries = "perf-queries"
	// perfMinRuns is the fewest runs of a measured statement (docs/conventions.md §15: the median of at least 20).
	perfMinRuns = 20
)

func init() {
	registerCommand(cmdPerfQueries, runPerfQueries)
}

// perfEnvAllowed refuses every environment but dev and ci (the value of YT_ENV, exactly; unset counts as production,
// the fail-closed rule of config.Production).
// Its own set, so that a change to another feature's environments never widens it.
func perfEnvAllowed(cmd, env string) error {
	if env != "dev" && env != "ci" {
		return fmt.Errorf("%s: refused: YT_ENV must be dev or ci (got %q); the tool drops indexes and sends load", cmd, env)
	}
	return nil
}

// perfStep is one statement of a script.
type perfStep struct {
	Phase  string // "setup", "before" or "after"
	SQL    string // without the final ';'
	Query  string // the name, when the statement is measured
	Repeat int    // times per run (1 unless repeat=n)
	Line   int    // the line the statement starts on
}

var (
	perfMarkerRe = regexp.MustCompile(`^--\s*perf:\s*(.*)$`)
	perfQueryRe  = regexp.MustCompile(`^query\s+([A-Za-z0-9_.-]+)(?:\s+repeat=(\d+))?$`)
	perfVarRe    = regexp.MustCompile(`:'([A-Za-z_][A-Za-z0-9_]*)'`)
	perfVerbRe   = regexp.MustCompile(`^(?i)(select|execute|with|values|insert|update|delete|table)\b`)
)

// perfTxSkipped are the statements of a script that the tool drops because it owns the transaction.
var perfTxSkipped = map[string]bool{"BEGIN": true, "BEGIN WORK": true, "BEGIN TRANSACTION": true,
	"START TRANSACTION": true, "ROLLBACK": true, "ROLLBACK WORK": true, "ROLLBACK TRANSACTION": true}

// perfSQLScan follows the quotes of one statement across its lines ('…', "…", $tag$…$tag$).
type perfSQLScan struct{ quote string }

var perfDollarRe = regexp.MustCompile(`^\$[A-Za-z_]*\$`)

// code returns line without a `--` comment outside quotes, and the byte positions of the ';' outside quotes.
func (s *perfSQLScan) code(line string) (string, []int) {
	var semis []int
	for i := 0; i < len(line); i++ {
		switch {
		case s.quote == "'" || s.quote == `"`:
			if line[i] == s.quote[0] {
				if i+1 < len(line) && line[i+1] == s.quote[0] {
					i++ // a doubled quote inside the string
				} else {
					s.quote = ""
				}
			}
		case s.quote != "":
			if strings.HasPrefix(line[i:], s.quote) {
				i += len(s.quote) - 1
				s.quote = ""
			}
		case strings.HasPrefix(line[i:], "--"):
			return line[:i], semis
		case line[i] == '\'' || line[i] == '"':
			s.quote = line[i : i+1]
		case line[i] == '$':
			if tag := perfDollarRe.FindString(line[i:]); tag != "" {
				s.quote = tag
				i += len(tag) - 1
			}
		case line[i] == ';':
			semis = append(semis, i)
		}
	}
	return line, semis
}

// parsePerfScript reads a script into its steps (the shape is in the file comment).
func parsePerfScript(src string, vars map[string]string) ([]perfStep, error) {
	var (
		steps   []perfStep
		phase   = "setup"
		seen    = map[string]bool{}
		pending *perfStep // a query marker waiting for its statement
		buf     []string
		start   int
		scan    perfSQLScan
	)
	names := map[string]map[string]bool{}
	for i, line := range strings.Split(src, "\n") {
		n := i + 1
		t := strings.TrimSpace(line)
		if len(buf) == 0 {
			switch {
			case t == "":
				continue
			case strings.HasPrefix(t, "--"):
				m := perfMarkerRe.FindStringSubmatch(t)
				if m == nil {
					continue
				}
				d, _, _ := strings.Cut(m[1], "--") // a marker may carry a comment of its own
				d = strings.TrimSpace(d)
				switch {
				case d == "before" || d == "after":
					if pending != nil {
						return nil, fmt.Errorf("line %d: marker %q follows query %s, which has no statement", n, d, pending.Query)
					}
					if seen[d] {
						return nil, fmt.Errorf("line %d: a second %q marker", n, d)
					}
					seen[d], phase = true, d
				case strings.HasPrefix(d, "query"):
					q := perfQueryRe.FindStringSubmatch(d)
					if q == nil {
						return nil, fmt.Errorf("line %d: %q: want `-- perf: query <name> [repeat=<n>]`", n, t)
					}
					if phase == "setup" {
						return nil, fmt.Errorf("line %d: query %s before a `-- perf: before` or `-- perf: after` marker", n, q[1])
					}
					if pending != nil {
						return nil, fmt.Errorf("line %d: query %s follows query %s, which has no statement", n, q[1], pending.Query)
					}
					if names[q[1]] == nil {
						names[q[1]] = map[string]bool{}
					}
					if names[q[1]][phase] {
						return nil, fmt.Errorf("line %d: query %s twice in %s", n, q[1], phase)
					}
					names[q[1]][phase] = true
					rep := 1
					if q[2] != "" {
						rep, _ = strconv.Atoi(q[2])
						if rep < 1 || rep > 10000 {
							return nil, fmt.Errorf("line %d: repeat=%s: must be 1..10000", n, q[2])
						}
					}
					pending = &perfStep{Query: q[1], Repeat: rep}
				default:
					return nil, fmt.Errorf("line %d: unknown marker %q (before, after, query <name> [repeat=<n>])", n, t)
				}
				continue
			case strings.HasPrefix(t, `\echo`):
				continue
			case strings.HasPrefix(t, `\`):
				return nil, fmt.Errorf("line %d: psql meta-command %q: only \\echo is allowed", n, strings.Fields(t)[0])
			}
			start = n
		}
		if len(buf) > 0 && scan.quote == "" && perfMarkerRe.MatchString(t) {
			return nil, fmt.Errorf("line %d: marker inside the statement of line %d (its ';' is missing)", n, start)
		}
		code, semis := scan.code(line)
		buf = append(buf, code)
		ct := strings.TrimRight(code, " \t\r")
		ends := len(semis) > 0 && semis[len(semis)-1] == len(ct)-1 && scan.quote == ""
		if len(semis) > 1 || (len(semis) == 1 && !ends) {
			return nil, fmt.Errorf("line %d: more than one statement: one statement per step, its ';' at the end of a line", n)
		}
		if !ends {
			continue
		}
		stmt := strings.TrimSpace(strings.Join(buf, "\n"))
		stmt = strings.TrimSpace(strings.TrimSuffix(stmt, ";"))
		buf = nil
		var missing []string
		stmt = perfVarRe.ReplaceAllStringFunc(stmt, func(m string) string {
			name := perfVarRe.FindStringSubmatch(m)[1]
			v, ok := vars[name]
			if !ok {
				missing = append(missing, name)
				return m
			}
			return "'" + strings.ReplaceAll(v, "'", "''") + "'"
		})
		if len(missing) > 0 {
			return nil, fmt.Errorf("line %d: variable %s has no value: pass -var %s=<value>", start, missing[0], missing[0])
		}
		words := strings.Fields(strings.ToUpper(stmt))
		word, all := words[0], strings.Join(words, " ")
		switch {
		case perfTxSkipped[all]:
			if pending != nil {
				return nil, fmt.Errorf("line %d: query %s measures %s", start, pending.Query, all)
			}
			continue // the tool opens the transaction and always rolls it back
		case word == "COMMIT" || word == "END" || word == "ABORT" || word == "BEGIN" || word == "START" ||
			strings.HasPrefix(all, "PREPARE TRANSACTION") || strings.HasPrefix(all, "ROLLBACK PREPARED") ||
			(word == "ROLLBACK" && !strings.HasPrefix(all, "ROLLBACK TO")):
			return nil, fmt.Errorf("line %d: %s: a measurement script never ends its transaction (the tool rolls back)", start, all)
		}
		st := perfStep{Phase: phase, SQL: stmt, Repeat: 1, Line: start}
		if pending != nil {
			if !perfVerbRe.MatchString(stmt) {
				return nil, fmt.Errorf("line %d: query %s: EXPLAIN cannot measure %q", start, pending.Query, word)
			}
			if pending.Repeat > 1 && !strings.Contains(stmt, "{i}") {
				return nil, fmt.Errorf("line %d: query %s: repeat=%d needs {i} in the statement", start, pending.Query, pending.Repeat)
			}
			st.Query, st.Repeat, pending = pending.Query, pending.Repeat, nil
		}
		steps = append(steps, st)
	}
	switch {
	case len(buf) > 0:
		return nil, fmt.Errorf("line %d: statement without a final ';'", start)
	case pending != nil:
		return nil, fmt.Errorf("query %s has no statement", pending.Query)
	case len(names) == 0:
		return nil, errors.New("no `-- perf: query <name>` marker: nothing to measure")
	}
	return steps, nil
}

// perfPlan is what the tool reads from one EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON).
type perfPlan struct {
	Summary      string   // the root node and the scans: "Limit › Index Scan idx_x (bounties)"
	RowsRead     int64    // rows the scans produced or removed by a filter or recheck, over all loops
	RowsReturned int64    // rows of the root node
	Buffers      int64    // shared hit + read of the root node (it includes its children)
	ExecMs       float64  // "Execution Time"
	Relations    []string // the tables the scans read, sorted
}

type explainNode struct {
	NodeType       string        `json:"Node Type"`
	Relation       string        `json:"Relation Name"`
	Index          string        `json:"Index Name"`
	ActualRows     float64       `json:"Actual Rows"`
	ActualLoops    float64       `json:"Actual Loops"`
	RemovedFilter  float64       `json:"Rows Removed by Filter"`
	RemovedRecheck float64       `json:"Rows Removed by Index Recheck"`
	SharedHit      int64         `json:"Shared Hit Blocks"`
	SharedRead     int64         `json:"Shared Read Blocks"`
	Plans          []explainNode `json:"Plans"`
}

// readPerfPlan reads the JSON of one EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON).
func readPerfPlan(raw []byte) (perfPlan, error) {
	var doc []struct {
		Plan          explainNode `json:"Plan"`
		ExecutionTime *float64    `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return perfPlan{}, fmt.Errorf("explain output: %w", err)
	}
	if len(doc) != 1 || doc[0].ExecutionTime == nil || doc[0].Plan.NodeType == "" {
		return perfPlan{}, errors.New("explain output: want one plan with an Execution Time (EXPLAIN ANALYZE, FORMAT JSON)")
	}
	root := doc[0].Plan
	p := perfPlan{ExecMs: *doc[0].ExecutionTime, Buffers: root.SharedHit + root.SharedRead,
		RowsReturned: int64(root.ActualRows * max(root.ActualLoops, 1))}
	var scans []string
	rels := map[string]bool{}
	var walk func(n explainNode)
	walk = func(n explainNode) {
		if n.Relation != "" || n.Index != "" {
			s := n.NodeType
			switch {
			case n.Index != "" && n.Relation != "":
				s += " " + n.Index + " (" + n.Relation + ")"
			case n.Index != "":
				s += " " + n.Index
			default:
				s += " (" + n.Relation + ")"
			}
			if n.ActualLoops == 0 {
				s += " [never executed]"
			}
			if !slices.Contains(scans, s) {
				scans = append(scans, s)
			}
			if n.Relation != "" {
				rels[n.Relation] = true
			}
			// a Bitmap Index Scan's rows are index entries; its Bitmap Heap Scan counts the same rows again
			if n.NodeType != "Bitmap Index Scan" {
				p.RowsRead += int64((n.ActualRows + n.RemovedFilter + n.RemovedRecheck) * max(n.ActualLoops, 1))
			}
		}
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(root)
	switch {
	case len(scans) == 0:
		p.Summary = root.NodeType
	case root.Relation != "" || root.Index != "":
		p.Summary = strings.Join(scans, " + ")
	default:
		p.Summary = root.NodeType + " › " + strings.Join(scans, " + ")
	}
	for r := range rels {
		p.Relations = append(p.Relations, r)
	}
	slices.Sort(p.Relations)
	return p, nil
}

// perfQueryResult is one measured statement in one phase.
type perfQueryResult struct {
	Plan       perfPlan  // of the first measured run (repeat=n: the first statement's plan, rows summed over the n)
	ExecMs     []float64 // per run, server side (EXPLAIN's Execution Time, summed over repeat)
	RoundMs    []float64 // per run, client side: the plain statements sent and every row read, over the connection
	Buffers    []float64 // per run, summed over repeat
	Statements int
	// PlanChanged is "from run k: <summary>" when a later run had another plan (a prepared statement switching from
	// custom to generic plans); empty when every run had the plan shown.
	PlanChanged string
}

// planCell is the plan of the table: the first run's, and the later one when it changed.
func (r *perfQueryResult) planCell() string {
	s := "`" + r.Plan.Summary + "`"
	if r.PlanChanged != "" {
		s += " **plan changed** " + r.PlanChanged
	}
	return s
}

// perfQueryRow is one line of the table: a statement name, its phases.
type perfQueryRow struct {
	Name          string
	Before, After *perfQueryResult
}

// perfRatio is before ÷ after ("2.5×": after needs 2.5 times less), "—" when one side is missing or zero.
func perfRatio(before, after float64, ok bool) string {
	if !ok || before == 0 || after == 0 {
		return "—"
	}
	r := before / after
	switch {
	case r >= 100:
		return fmt.Sprintf("%.0f×", r)
	case r >= 10:
		return fmt.Sprintf("%.1f×", r)
	default:
		return fmt.Sprintf("%.2f×", r)
	}
}

func perfMs(v float64) string {
	switch {
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 1:
		return fmt.Sprintf("%.2f", v)
	default:
		return fmt.Sprintf("%.3f", v)
	}
}

// perfQueryColumns are the columns of the table perf-queries prints (TestNfrPerf_QueriesTableColumns).
var perfQueryColumns = []string{"query", "field", "before", "after", "ratio (before ÷ after)"}

// perfQueryFields are the rows of each statement, docs/conventions.md §15 "query and batch".
var perfQueryFields = []string{"plan (node, index)", "rows read (≈) / returned", "time, ms (median, server)",
	"round trip, ms (median, client)", "buffers, hit + read (median)", "statements per request"}

// formatPerfQueryTable prints the Markdown table of the rows.
func formatPerfQueryTable(rows []perfQueryRow, runs int) string {
	var b strings.Builder
	b.WriteString("| " + strings.Join(perfQueryColumns, " | ") + " |\n")
	b.WriteString("|" + strings.Repeat("---|", len(perfQueryColumns)) + "\n")
	cell := func(r *perfQueryResult, f func(*perfQueryResult) string) string {
		if r == nil {
			return "—"
		}
		return f(r)
	}
	for _, row := range rows {
		both := row.Before != nil && row.After != nil
		num := func(f func(*perfQueryResult) float64) (string, string, string) {
			var bv, av float64
			if row.Before != nil {
				bv = f(row.Before)
			}
			if row.After != nil {
				av = f(row.After)
			}
			return cell(row.Before, func(*perfQueryResult) string { return perfMs(bv) }),
				cell(row.After, func(*perfQueryResult) string { return perfMs(av) }), perfRatio(bv, av, both)
		}
		lines := make([][3]string, 0, len(perfQueryFields))
		lines = append(lines, [3]string{
			cell(row.Before, func(r *perfQueryResult) string { return r.planCell() }),
			cell(row.After, func(r *perfQueryResult) string { return r.planCell() }), "",
		})
		lines = append(lines, [3]string{
			cell(row.Before, func(r *perfQueryResult) string { return fmt.Sprintf("%d / %d", r.Plan.RowsRead, r.Plan.RowsReturned) }),
			cell(row.After, func(r *perfQueryResult) string { return fmt.Sprintf("%d / %d", r.Plan.RowsRead, r.Plan.RowsReturned) }), "",
		})
		if row.Before != nil && row.After != nil {
			lines[1][2] = perfRatio(float64(row.Before.Plan.RowsRead), float64(row.After.Plan.RowsRead), true) + " (rows read)"
		}
		b1, a1, r1 := num(func(r *perfQueryResult) float64 { return median(r.ExecMs) })
		b2, a2, r2 := num(func(r *perfQueryResult) float64 { return median(r.RoundMs) })
		lines = append(lines, [3]string{b1, a1, r1}, [3]string{b2, a2, r2})
		bb, ab, rb := num(func(r *perfQueryResult) float64 { return median(r.Buffers) })
		if row.Before != nil {
			bb = fmt.Sprintf("%.0f", median(row.Before.Buffers))
		}
		if row.After != nil {
			ab = fmt.Sprintf("%.0f", median(row.After.Buffers))
		}
		lines = append(lines, [3]string{bb, ab, rb})
		lines = append(lines, [3]string{
			cell(row.Before, func(r *perfQueryResult) string { return strconv.Itoa(r.Statements) }),
			cell(row.After, func(r *perfQueryResult) string { return strconv.Itoa(r.Statements) }), "",
		})
		for i, f := range perfQueryFields {
			name := ""
			if i == 0 {
				name = "`" + row.Name + "`"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", name, f, lines[i][0], lines[i][1], lines[i][2])
		}
	}
	fmt.Fprintf(&b, "\n%d runs per statement after one unmeasured run; time and buffers are medians.\n", runs)
	return b.String()
}

func runPerfQueries(ctx context.Context, _ Deps) error {
	if err := perfEnvAllowed(cmdPerfQueries, os.Getenv("YT_ENV")); err != nil {
		return err
	}
	fs := flag.NewFlagSet(cmdPerfQueries, flag.ContinueOnError)
	runs := fs.Int("runs", perfMinRuns, "measured runs per statement (at least 20)")
	outDir := fs.String("out-dir", "../perf/.data", "where the entry file is written")
	name := fs.String("name", "", "topic of the entry file (default: the first script's name)")
	agent := fs.String("agent", perfAgentName(os.Getenv("YT_NS")), "agent name of the entry (a-ledger, b-content, c-frontend, d-ai)")
	vars := map[string]string{}
	fs.Func("var", "name=value for :'name' in the scripts (repeatable)", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return fmt.Errorf("-var %q: want name=value", s)
		}
		vars[k] = v
		return nil
	})
	if err := fs.Parse(os.Args[2:]); err != nil {
		return err
	}
	if *runs < perfMinRuns {
		return fmt.Errorf("%s: -runs %d: at least %d (docs/conventions.md §15)", cmdPerfQueries, *runs, perfMinRuns)
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("%s: no script: worker %s [-runs 20] [-var k=v] <script.sql> [more scripts]", cmdPerfQueries, cmdPerfQueries)
	}
	dsn := os.Getenv("YT_TEST_PG_DSN")
	if dsn == "" {
		return fmt.Errorf("%s: YT_TEST_PG_DSN is not set: the scripts run only on your own namespace's test database", cmdPerfQueries)
	}
	type scriptOut struct {
		path   string
		rows   []perfQueryRow
		tables map[string]int64
	}
	var outs []scriptOut
	for _, path := range fs.Args() {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", cmdPerfQueries, err)
		}
		steps, err := parsePerfScript(string(raw), vars)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", cmdPerfQueries, path, err)
		}
		fmt.Fprintf(os.Stderr, "%s: %s: %d statements, %d runs each\n", cmdPerfQueries, path, len(steps), *runs)
		rows, tables, err := measurePerfScript(ctx, dsn, steps, *runs)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", cmdPerfQueries, path, err)
		}
		outs = append(outs, scriptOut{path: path, rows: rows, tables: tables})
	}
	var body strings.Builder
	var data []string
	for _, o := range outs {
		fmt.Fprintf(&body, "### `%s`\n\n%s\n", perfRepoPath(o.path), formatPerfQueryTable(o.rows, *runs))
		names := make([]string, 0, len(o.tables))
		for t := range o.tables {
			names = append(names, t)
		}
		slices.Sort(names)
		for _, t := range names {
			data = append(data, fmt.Sprintf("%s %d rows", t, o.tables[t]))
		}
	}
	fmt.Print(body.String())
	topic := *name
	if topic == "" {
		topic = strings.TrimSuffix(filepath.Base(fs.Arg(0)), filepath.Ext(fs.Arg(0)))
	}
	scripts := make([]string, 0, fs.NArg())
	for _, p := range fs.Args() {
		scripts = append(scripts, perfRepoPath(p))
	}
	head := perfGitCommit(ctx)
	entry := perfEntry{
		Agent: *agent, Kind: "query", Topic: topic, Date: time.Now(),
		Commits:  fmt.Sprintf("%s (before = the same transaction after the script's `-- perf: before` statements, rolled back)", head),
		Machine:  perfMachine(),
		Data:     strings.Join(data, ", ") + " (counted inside the transaction, after the seed; all rolled back)",
		Command:  fmt.Sprintf("make perf-queries SCRIPTS=%q%s RUNS=%d", strings.Join(scripts, " "), perfVarsArg(vars), *runs),
		Runs:     fmt.Sprintf("%d per statement after one unmeasured run; medians shown", *runs),
		Body:     body.String(),
		NotFound: []string{"statements per request of the route: perf-queries measures statements, not routes (perf-compare reads db_queries from the request log)"},
	}
	path, err := entry.write(*outDir)
	if err != nil {
		return fmt.Errorf("%s: %w", cmdPerfQueries, err)
	}
	fmt.Fprintf(os.Stderr, "%s: entry written to %s (copy it to docs/perf/entries/ and fill in the reading)\n", cmdPerfQueries, path)
	return nil
}

// measurePerfScript runs steps in one transaction on a connection of its own and rolls back.
func measurePerfScript(ctx context.Context, dsn string, steps []perfStep, runs int) ([]perfQueryRow, map[string]int64, error) {
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, errors.New("YT_TEST_PG_DSN: cannot be parsed") // never echo the DSN: it holds a password
	}
	// The simple protocol: one round trip per statement, as the server's queries have once prepared, and the
	// script's own PREPARE/EXECUTE work as written.
	cc.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return nil, nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // always: nothing of a measurement stays
	// a DROP INDEX on a busy table would wait for every reader; give up instead
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
		return nil, nil, err
	}
	results := map[string]map[string]*perfQueryResult{}
	var order []string
	rels := map[string]bool{}
	for _, st := range steps {
		if st.Query == "" {
			if _, err := tx.Exec(ctx, st.SQL); err != nil {
				return nil, nil, fmt.Errorf("line %d: %w", st.Line, err)
			}
			if err := perfInTx(tx); err != nil {
				return nil, nil, fmt.Errorf("line %d: %w", st.Line, err)
			}
			continue
		}
		fmt.Fprintf(os.Stderr, "  %s %s\n", st.Phase, st.Query)
		res, err := measurePerfQuery(ctx, tx, st, runs)
		if err != nil {
			return nil, nil, fmt.Errorf("line %d, query %s: %w", st.Line, st.Query, err)
		}
		if results[st.Query] == nil {
			results[st.Query] = map[string]*perfQueryResult{}
			order = append(order, st.Query)
		}
		results[st.Query][st.Phase] = res
		for _, r := range res.Plan.Relations {
			rels[r] = true
		}
	}
	tables := map[string]int64{}
	for r := range rels {
		var n int64
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{r}.Sanitize()).Scan(&n); err != nil {
			return nil, nil, fmt.Errorf("count %s: %w", r, err)
		}
		tables[r] = n
	}
	rows := make([]perfQueryRow, 0, len(order))
	for _, name := range order {
		rows = append(rows, perfQueryRow{Name: name, Before: results[name]["before"], After: results[name]["after"]})
	}
	return rows, tables, nil
}

// perfInTx stops a measurement whose transaction is no longer open: whatever ended it, the statements after it would
// run in autocommit and a DROP INDEX would stay.
func perfInTx(tx pgx.Tx) error {
	if s := tx.Conn().PgConn().TxStatus(); s != 'T' {
		return fmt.Errorf("the transaction is no longer open (status %q): stopped, nothing more is sent", s)
	}
	return nil
}

// measurePerfQuery runs one measured statement: one unmeasured run, then runs runs of (the plain statements timed
// on the client, then their EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)).
func measurePerfQuery(ctx context.Context, tx pgx.Tx, st perfStep, runs int) (*perfQueryResult, error) {
	stmts := make([]string, st.Repeat)
	for i := range stmts {
		stmts[i] = strings.ReplaceAll(st.SQL, "{i}", strconv.Itoa(i+1))
	}
	res := &perfQueryResult{Statements: st.Repeat}
	for run := 0; run <= runs; run++ {
		began := time.Now()
		for _, s := range stmts {
			rows, err := tx.Query(ctx, s)
			if err != nil {
				return nil, err
			}
			for rows.Next() { // read every row: the round trip includes the result
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
		round := float64(time.Since(began)) / float64(time.Millisecond)
		var exec, buffers float64
		for i, s := range stmts {
			var raw []byte
			if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+s).Scan(&raw); err != nil {
				return nil, err
			}
			p, err := readPerfPlan(raw)
			if err != nil {
				return nil, err
			}
			switch {
			case run == 1 && i == 0:
				res.Plan = p
			case run == 1: // repeat=n: the rows of every statement of the request
				res.Plan.RowsRead += p.RowsRead
				res.Plan.RowsReturned += p.RowsReturned
			case run > 1 && i == 0 && res.PlanChanged == "" && p.Summary != res.Plan.Summary:
				// a prepared statement may switch from custom to generic plans after five executions: the times
				// of the later runs then belong to another plan, and the table says so
				res.PlanChanged = fmt.Sprintf("from run %d: %s", run, p.Summary)
			}
			exec += p.ExecMs
			buffers += float64(p.Buffers)
		}
		if run == 0 {
			continue // warms the cache and the plan; not recorded
		}
		if err := perfInTx(tx); err != nil {
			return nil, err
		}
		res.ExecMs = append(res.ExecMs, exec)
		res.RoundMs = append(res.RoundMs, round)
		res.Buffers = append(res.Buffers, buffers)
	}
	return res, nil
}

// perfEntry is a file of docs/perf/entries/ in the format of docs/perf/README.md, written to perf/.data/.
type perfEntry struct {
	Agent, Kind, Topic                    string
	Date                                  time.Time
	Commits, Machine, Data, Command, Runs string
	Body                                  string   // the table(s)
	NotFound                              []string // "field: reason"
	Limits                                string
}

func (e perfEntry) write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s-%s.md", e.Date.Format("20060102"), e.Agent, e.Topic))
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return path, e.render(f)
}

func (e perfEntry) render(w io.Writer) error {
	limits := e.Limits
	if limits == "" {
		limits = "a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15)"
	}
	nf := "none"
	if len(e.NotFound) > 0 {
		nf = strings.Join(e.NotFound, "; ")
	}
	_, err := fmt.Fprintf(w, `# <what was changed, one line>
- agent, PR: %s, #NNN
- kind: %s
- commits: %s
- machine: %s
- data: %s
- command: %s
- runs: %s
- measured: %s

%s
- not collected: %s
- reading: <what the numbers say, 1–3 lines; from what size the change matters; "no gain" when that is the result>
- limits: %s
`, e.Agent, e.Kind, e.Commits, e.Machine, e.Data, e.Command, e.Runs, e.Date.UTC().Format(time.RFC3339), e.Body, nf, limits)
	return err
}

// perfVarsArg is ` VARS="k=v …"` of the command line in the entry, sorted; empty without variables.
func perfVarsArg(vars map[string]string) string {
	if len(vars) == 0 {
		return ""
	}
	kv := make([]string, 0, len(vars))
	for k, v := range vars {
		kv = append(kv, k+"="+v)
	}
	slices.Sort(kv)
	return fmt.Sprintf(" VARS=%q", strings.Join(kv, " "))
}

// perfAgentName maps a sandbox namespace to the agent name of journal and perf entries.
func perfAgentName(ns string) string {
	if n, ok := map[string]string{"a1": "a-ledger", "a2": "b-content", "a3": "d-ai", "a4": "c-frontend"}[ns]; ok {
		return n
	}
	return "owner"
}

// perfMachine describes where the tool runs; what else shares the machine is for the author to add.
func perfMachine() string {
	where := "the owner's host"
	if ns := os.Getenv("YT_NS"); ns != "" {
		where = "sandbox " + ns
	}
	mem := "memory unknown"
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
				if kb, err := strconv.ParseFloat(f[1], 64); err == nil {
					mem = fmt.Sprintf("%.0f GiB", kb/1024/1024)
				}
			}
		}
	}
	return fmt.Sprintf("%s (%d CPUs, %s); shared with: <fill in>", where, perfNumCPU(), mem)
}

// perfRepoPath shows a path relative to the repository (the tool runs in server/).
func perfRepoPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		if root, err := filepath.Abs(".."); err == nil {
			if rel, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(rel, "..") {
				return rel
			}
		}
	}
	return p
}

// Package perfkit holds what the two NFR-PERF measurement tools share (docs/conventions.md §15, CI-O-006):
// `make perf-queries` (server/tools/perfqueries) and `make perf-compare` (`worker perf-compare`, cmd/worker): the
// development-only refusal, the entry file of perf/.data/, the machine line, the git commit, medians and number
// formatting. Agent D (a3), by the owner's decision of 2026-12-29 (CI-D-017 (7)).
//
// No SQL in this package: it never talks to a database.
package perfkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// EnvAllowed refuses every environment but dev and ci (the value of YT_ENV, exactly; unset counts as production,
// the fail-closed rule of config.Production).
// Its own set, so that a change to another feature's environments never widens it.
func EnvAllowed(cmd, env string) error {
	if env != "dev" && env != "ci" {
		return fmt.Errorf("%s: refused: YT_ENV must be dev or ci (got %q); the tool drops indexes and sends load", cmd, env)
	}
	return nil
}

// Median of values (any order; not changed): the middle value, or the mean of the two middle values. 0 for none.
func Median(values []float64) float64 {
	n := len(values)
	if n == 0 {
		return 0
	}
	v := slices.Clone(values)
	slices.Sort(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

// Ms formats milliseconds with the precision that still says something at that size.
func Ms(v float64) string {
	switch {
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 1:
		return fmt.Sprintf("%.2f", v)
	default:
		return fmt.Sprintf("%.3f", v)
	}
}

// Entry is a file of docs/perf/entries/ in the format of docs/perf/README.md, written to perf/.data/.
type Entry struct {
	Agent, Kind, Topic                    string
	Date                                  time.Time
	Commits, Machine, Data, Command, Runs string
	Body                                  string   // the table(s)
	NotFound                              []string // "field: reason"
	Limits                                string
}

// Write writes the entry to dir as <date>-<agent>-<topic>.md and returns its path.
func (e Entry) Write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s-%s.md", e.Date.Format("20060102"), e.Agent, e.Topic))
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return path, e.Render(f)
}

// Render writes the entry, with placeholders for what only the author can say.
func (e Entry) Render(w io.Writer) error {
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

// AgentName maps a sandbox namespace to the agent name of journal and perf entries.
func AgentName(ns string) string {
	if n, ok := map[string]string{"a1": "a-ledger", "a2": "b-content", "a3": "d-ai", "a4": "c-frontend"}[ns]; ok {
		return n
	}
	return "owner"
}

// NumCPU is the CPUs this process may use.
func NumCPU() int { return runtime.NumCPU() }

// Machine describes where the tool runs; what else shares the machine is for the author to add.
func Machine() string {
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
	return fmt.Sprintf("%s (%d CPUs, %s); shared with: <fill in>", where, NumCPU(), mem)
}

// RepoPath shows a path relative to the repository (the tools run in server/).
func RepoPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		if root, err := filepath.Abs(".."); err == nil {
			if rel, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(rel, "..") {
				return rel
			}
		}
	}
	return p
}

// Git runs git in the repository (the tools run in server/) and returns its trimmed output.
func Git(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", ".."}, args...)...).Output() //nolint:gosec // git with the tools' own arguments; perf-compare checks BASE with rev-parse --verify first
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// GitCommit is HEAD's short id, marked when the working tree has changes (what the "after" build is).
func GitCommit(ctx context.Context) string {
	head, err := Git(ctx, "rev-parse", "--short=12", "HEAD")
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	if st, err := Git(ctx, "status", "--porcelain", "--", "server", "db", "perf"); err == nil && st != "" {
		head += " + uncommitted changes"
	}
	return head
}

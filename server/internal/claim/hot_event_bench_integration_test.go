//go:build integration

package claim

import (
	"context"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// TestPerfHotEventRun times one hot-score-updater run (Recompute over the one claim of an event, after a new comment)
// over real connections to the namespace database and Redis, for docs/conventions.md §15
// (docs/perf/entries/20270102-b-content-hot-event-run.md). It runs only with YT_PERF_HOT_RUNS=<n> set, and logs the
// median, P90 and max time and the statements per run for two cases: a claim outside a full list that stays below
// its lowest member (what S2's uniform pick over 100 500 claims mostly does) and a listed claim whose score goes up
// (S3: every vote on one claim). It uses only Recompute, so the same file measures the code before this change.
func TestPerfHotEventRun(t *testing.T) {
	runs, _ := strconv.Atoi(os.Getenv("YT_PERF_HOT_RUNS"))
	if runs <= 0 {
		t.Skip("YT_PERF_HOT_RUNS not set (a measurement, not a test)")
	}
	for _, listed := range []bool{false, true} {
		name := map[bool]string{false: "outside", true: "listed"}[listed]
		t.Run(name, func(t *testing.T) {
			e := newHotEnv(t, 0)
			if e.rdb == nil {
				t.Skip("YT_TEST_REDIS_ADDR not set")
			}
			ctx := context.Background()
			cfg, err := LoadHotConfig(ctx, e.job.Params)
			require.NoError(t, err)
			now := e.clk.Now()
			base := make([]string, cfg.TopN)
			for i := range base {
				base[i] = e.claim(now.Add(-time.Duration(cfg.TopN-i) * time.Minute))
				e.comments(base[i], 50, "visible", now) // score 100
			}
			_, err = e.job.Recompute(ctx, base)
			require.NoError(t, err)
			target := e.claim(now.Add(-2 * time.Hour))
			if listed {
				target = base[0]
			}
			times := make([]time.Duration, 0, runs)
			var stmts int64
			for i := range runs + 5 { // the first 5 are warm-up, not measured
				if !listed && i%40 == 0 {
					e.exec(`UPDATE comments SET status = 'folded' WHERE claim_id = $1`, target) // stay below 100
				}
				e.comments(target, 1, "visible", now)
				sctx, st := db.WithStats(ctx)
				start := time.Now()
				_, err := e.job.Recompute(sctx, []string{target})
				d := time.Since(start)
				require.NoError(t, err)
				if i >= 5 {
					times = append(times, d)
					stmts += st.Queries()
				}
			}
			slices.Sort(times)
			t.Logf("case=%s runs=%d median_ms=%.3f p90_ms=%.3f max_ms=%.3f stmts_per_run=%.2f", name, runs,
				ms(times[len(times)/2]), ms(times[len(times)*9/10]), ms(times[len(times)-1]), float64(stmts)/float64(runs))
		})
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

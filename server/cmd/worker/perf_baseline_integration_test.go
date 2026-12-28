//go:build integration

package main

// The Go baseline run of NFR-PERF, for a machine without k6 (the agent sandbox), with the driver of perf_driver.go.
// It does not replace the k6 run the feature flips on; its numbers are a first baseline, recorded in perf/README.md
// with the machine. To compare two builds, use `make perf-compare` (perf_compare.go) instead.
//
// It runs only when YT_PERF_BASE_URL is set (the API server, not the edge):
//
//	YT_PERF_BASE_URL=http://127.0.0.1:18080 [YT_PERF_SCENARIO=s1_read|s2_write] [YT_PERF_QPS=200] [YT_PERF_SECONDS=60] \
//	  [YT_PERF_ROUTES=lookupClaims/miss] [YT_PERF_SEED=../perf/.data/seed.json] go test -tags integration -count=1 -v -run '^TestNfrPerf_Baseline' ./cmd/worker/

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// TestNfrPerf_Baseline_Integration sends the scenario's mix at YT_PERF_QPS for YT_PERF_SECONDS (after a 5 s
// warm-up that is not measured), then reports per route the requests, the achieved rate, the errors by status and
// P50/P95/P99/max, and holds them to the targets of perf/config.json. Skipped without YT_PERF_BASE_URL.
func TestNfrPerf_Baseline_Integration(t *testing.T) {
	base := os.Getenv("YT_PERF_BASE_URL")
	if base == "" {
		t.Skip("YT_PERF_BASE_URL not set: the baseline driver needs a running API server (perf/README.md)")
	}
	cfg := loadPerfConfig(t)
	name := envOr("YT_PERF_SCENARIO", "s1_read")
	sc, ok := cfg.Scenarios[name]
	require.True(t, ok && len(sc.Profiles["smoke"].Stages) > 0, "YT_PERF_SCENARIO %s: an arrival-rate scenario of config.json", name)
	qps, err := strconv.ParseFloat(envOr("YT_PERF_QPS", fmt.Sprint(sc.Profiles["smoke"].peak())), 64)
	require.NoError(t, err)
	secs, err := strconv.Atoi(envOr("YT_PERF_SECONDS", "60"))
	require.NoError(t, err)
	maxInFlight := sc.Profiles["full"].MaxVUs

	raw, err := os.ReadFile(envOr("YT_PERF_SEED", filepath.Join(perfDir, ".data", "seed.json")))
	require.NoError(t, err, "run make perf-seed first")
	var seed perfSeedFile
	require.NoError(t, json.Unmarshal(raw, &seed))
	require.Equal(t, perfSeedVersion, seed.Version)
	require.True(t, time.Until(seed.ExpiresAt) > time.Duration(secs+30)*time.Second, "seed tokens expire too soon: make perf-tokens")
	require.True(t, len(seed.Claims) > 0 && ids.ValidULID(seed.Claims[0].ID))

	// YT_PERF_ROUTES (route or route/variant, comma separated) narrows the mix, for example to profile one route
	var only []string
	for _, r := range strings.Split(os.Getenv("YT_PERF_ROUTES"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			only = append(only, r)
		}
	}
	mix, err := perfMix(cfg, name, only)
	require.NoError(t, err)

	d := newPerfDriver(cfg, seed, base, maxInFlight)
	load := d.run(context.Background(), mix, qps, 5, secs, maxInFlight, nil)
	require.NotEmpty(t, load.Samples, "no request was measured")

	p99Target := cfg.Targets.WriteP99Ms
	if sc.Kind == "read" {
		p99Target = cfg.Targets.ReadP99Ms
	}
	routes := perfStats(load.Samples, load.Elapsed, func(s perfSample) string { return s.route })
	all := routes[len(routes)-1]
	t.Logf("NFR-PERF baseline %s: %.0f QPS offered for %d s, %d requests in %.1f s (%.1f/s achieved), %d failed, %d dropped, target P99 ≤ %.0f ms (nearest rank)",
		name, qps, secs, all.Count, load.Elapsed.Seconds(), all.QPS, all.Errors, load.Dropped, p99Target)
	t.Logf("%-14s %7s %8s %6s %8s %8s %8s %8s  %s", "route", "count", "qps", "errors", "p50 ms", "p95 ms", "p99 ms", "max ms", "errors by status")
	for _, r := range routes {
		t.Logf("%-14s %7d %8.1f %6d %8.1f %8.1f %8.1f %8.1f  %s", r.Name, r.Count, r.QPS, r.Errors, r.P50, r.P95, r.P99, r.Max, r.Statuses())
		if r.Name == "all" {
			continue
		}
		assert.LessOrEqual(t, r.P99, p99Target, "%s: P99 (PRD: at most the target)", r.Name)
		if sc.Kind == "write" { // CI-D-014 (2): printed, never failing
			verdict := "over"
			if r.P99 <= cfg.Targets.WriteP99ReportMs {
				verdict = "within"
			}
			t.Logf("  report only: %s P99 %.1f ms, %s %.0f ms", r.Name, r.P99, verdict, cfg.Targets.WriteP99ReportMs)
		}
	}
	for _, v := range perfStats(load.Samples, load.Elapsed, func(s perfSample) string { return s.variant }) {
		if v.Name != "all" {
			t.Logf("  %-22s %7d %8.1f %8.1f %8.1f %8.1f %8.1f", v.Name, v.Count, v.QPS, v.P50, v.P95, v.P99, v.Max)
		}
	}
	assert.Less(t, all.ErrorRate(), cfg.Targets.MaxErrorRate, "error rate (architecture 13.3: below 0.1 %)")
	assert.LessOrEqual(t, float64(load.Dropped), float64(all.Count)*0.001, "dropped requests")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

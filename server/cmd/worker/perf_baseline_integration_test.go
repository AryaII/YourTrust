//go:build integration

package main

// The Go baseline driver of NFR-PERF, for a machine without k6 (the agent sandbox): the same scenarios
// (perf/config.json), the same seed file and the same request variants as perf/lib.js (TestNfrPerf_MixesAreConsistent
// keeps the lists equal), sent as an open model at a fixed rate with the standard library. It does not replace the
// k6 run the feature flips on; its numbers are a first baseline, recorded in perf/README.md with the machine.
//
// It runs only when YT_PERF_BASE_URL is set (the API server, not the edge):
//
//	YT_PERF_BASE_URL=http://127.0.0.1:18080 [YT_PERF_SCENARIO=s1_read|s2_write] [YT_PERF_QPS=200] [YT_PERF_SECONDS=60] \
//	  [YT_PERF_SEED=../perf/.data/seed.json] go test -tags integration -count=1 -v -run '^TestNfrPerf_Baseline' ./cmd/worker/

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

type perfSample struct {
	route   string
	variant string
	status  int
	ms      float64
}

// perfDriver builds the requests of perf/lib.js request() from the seed file.
type perfDriver struct {
	cfg  perfConfig
	seed perfSeedFile
	base string
	http *http.Client
	seq  atomic.Int64
}

func (d *perfDriver) voter() perfUser {
	return d.seed.Users[d.seed.Authors+rand.IntN(len(d.seed.Users)-d.seed.Authors)]
}

func (d *perfDriver) claim() perfClaim { return d.seed.Claims[rand.IntN(len(d.seed.Claims))] }

func (d *perfDriver) key() string {
	return fmt.Sprintf("go-%d-%d", time.Now().UnixNano(), d.seq.Add(1))
}

// build returns method, URL, body, token and Idempotency-Key of one request of variant ("route/variant").
func (d *perfDriver) build(variant string) (route, method, u string, body any, token, key string) {
	route = strings.SplitN(variant, "/", 2)[0]
	r := d.cfg.Routes[route]
	path, query := r.Path, ""
	switch variant {
	case "lookupClaims/hit":
		c := d.claim()
		body = map[string]any{"url": c.URL, "domain_hash": d.seed.DomainHash, "title": c.Title}
	case "lookupClaims/miss":
		c := d.claim()
		body = map[string]any{"url": fmt.Sprintf("https://%s/miss/go-%d", d.seed.Host, d.seq.Add(1)), "domain_hash": d.seed.DomainHash, "title": c.Topic}
	case "getClaim/guest":
		path = strings.Replace(path, "{claim_id}", d.claim().ID, 1)
	case "getClaim/user":
		path, token = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token
	case "getHotClaims/guest":
		query = "page=" + strconv.Itoa(1+rand.IntN(5))
	case "searchClaims/guest":
		query = "q=" + url.QueryEscape(d.seed.SearchTerms[rand.IntN(len(d.seed.SearchTerms))]) + "&page=1"
	case "castVote/like":
		path, token, key = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token, d.key()
		body = map[string]any{"kind": "like", "value": []string{"like", "dislike"}[rand.IntN(2)]}
	case "castVote/credibility":
		path, token, key = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token, d.key()
		body = map[string]any{"kind": "credibility", "value": []string{"credible", "partly_credible", "not_credible"}[rand.IntN(3)]}
	case "createComment/user":
		path, token, key = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token, d.key()
		body = map[string]any{"body": "压测评论 " + d.key()}
	default:
		panic("no request for " + variant)
	}
	u = d.base + path
	if query != "" {
		u += "?" + query
	}
	return route, r.Method, u, body, token, key
}

func (d *perfDriver) do(ctx context.Context, variant string) perfSample {
	route, method, u, body, token, key := d.build(variant)
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return perfSample{route: route, variant: variant, status: -1}
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	start := time.Now()
	resp, err := d.http.Do(req)
	if err != nil {
		return perfSample{route: route, variant: variant, status: -1, ms: float64(time.Since(start)) / float64(time.Millisecond)}
	}
	_, _ = io.Copy(io.Discard, resp.Body) // the latency includes the whole body, as k6's http_req_duration does
	_ = resp.Body.Close()
	return perfSample{route: route, variant: variant, status: resp.StatusCode, ms: float64(time.Since(start)) / float64(time.Millisecond)}
}

// percentile is the nearest-rank percentile of sorted values.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted))*p/100+0.999999) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}

// TestNfrPerf_Baseline_Integration sends the scenario's mix at YT_PERF_QPS for YT_PERF_SECONDS (after a 5 s
// warm-up that is not measured), then reports per route count, errors and P50/P95/P99/max, and holds them to the
// targets of perf/config.json. Skipped without YT_PERF_BASE_URL.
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

	d := &perfDriver{cfg: cfg, seed: seed, base: strings.TrimRight(base, "/"), http: &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{MaxIdleConns: maxInFlight, MaxIdleConnsPerHost: maxInFlight, IdleConnTimeout: time.Minute},
	}}
	var total float64
	for _, e := range sc.Mix {
		total += e.Weight
	}
	pick := func() string {
		x := rand.Float64() * total
		for _, e := range sc.Mix {
			if x -= e.Weight; x < 0 {
				return e.Route + "/" + e.Variant
			}
		}
		return sc.Mix[len(sc.Mix)-1].Route + "/" + sc.Mix[len(sc.Mix)-1].Variant
	}

	ctx := context.Background()
	sem := make(chan struct{}, maxInFlight)
	var (
		mu      sync.Mutex
		samples []perfSample
		wg      sync.WaitGroup
		dropped int
	)
	run := func(seconds int, record bool) {
		n := int(qps * float64(seconds))
		interval := time.Duration(float64(time.Second) / qps)
		start := time.Now()
		for i := range n {
			if wait := time.Until(start.Add(time.Duration(i) * interval)); wait > 0 {
				time.Sleep(wait)
			}
			select {
			case sem <- struct{}{}:
			default:
				if record {
					dropped++ // every connection is busy: the rate is not being offered (k6 dropped_iterations)
				}
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := d.do(ctx, pick())
				<-sem
				if record {
					mu.Lock()
					samples = append(samples, s)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}
	run(5, false)
	began := time.Now()
	run(secs, true)
	elapsed := time.Since(began)
	require.NotEmpty(t, samples, "no request was measured")

	byRoute, byVariant := map[string][]float64{}, map[string][]float64{}
	errs := map[string]map[int]int{}
	var failed int
	for _, s := range samples {
		byRoute[s.route] = append(byRoute[s.route], s.ms)
		byVariant[s.variant] = append(byVariant[s.variant], s.ms)
		if s.status != http.StatusOK && s.status != http.StatusCreated {
			failed++
			if errs[s.route] == nil {
				errs[s.route] = map[int]int{}
			}
			errs[s.route][s.status]++
		}
	}
	p99Target := cfg.Targets.WriteP99Ms
	if sc.Kind == "read" {
		p99Target = cfg.Targets.ReadP99Ms
	}
	t.Logf("NFR-PERF baseline %s: %.0f QPS offered for %d s, %d requests in %.1f s (%.1f/s), %d failed, %d dropped, target P99 ≤ %.0f ms (nearest rank)",
		name, qps, secs, len(samples), elapsed.Seconds(), float64(len(samples))/elapsed.Seconds(), failed, dropped, p99Target)
	t.Logf("%-14s %7s %6s %8s %8s %8s %8s  %s", "route", "count", "errors", "p50 ms", "p95 ms", "p99 ms", "max ms", "error statuses")
	routes := make([]string, 0, len(byRoute))
	for r := range byRoute {
		routes = append(routes, r)
	}
	slices.Sort(routes)
	all := make([]float64, 0, len(samples))
	for _, r := range routes {
		v := byRoute[r]
		slices.Sort(v)
		all = append(all, v...)
		n := 0
		for _, c := range errs[r] {
			n += c
		}
		t.Logf("%-14s %7d %6d %8.1f %8.1f %8.1f %8.1f  %v", r, len(v), n, percentile(v, 50), percentile(v, 95), percentile(v, 99), v[len(v)-1], errs[r])
		assert.LessOrEqual(t, percentile(v, 99), p99Target, "%s: P99 (PRD: at most the target)", r)
		if sc.Kind == "write" { // CI-D-014 (2): printed, never failing
			verdict := "over"
			if percentile(v, 99) <= cfg.Targets.WriteP99ReportMs {
				verdict = "within"
			}
			t.Logf("  report only: %s P99 %.1f ms, %s %.0f ms", r, percentile(v, 99), verdict, cfg.Targets.WriteP99ReportMs)
		}
	}
	variants := make([]string, 0, len(byVariant))
	for v := range byVariant {
		variants = append(variants, v)
	}
	slices.Sort(variants)
	for _, name := range variants {
		v := byVariant[name]
		slices.Sort(v)
		t.Logf("  %-22s %7d %8.1f %8.1f %8.1f %8.1f", name, len(v), percentile(v, 50), percentile(v, 95), percentile(v, 99), v[len(v)-1])
	}
	slices.Sort(all)
	t.Logf("%-14s %7d %6d %8.1f %8.1f %8.1f %8.1f", "all", len(all), failed, percentile(all, 50), percentile(all, 95), percentile(all, 99), all[len(all)-1])
	assert.Less(t, float64(failed)/float64(len(samples)), cfg.Targets.MaxErrorRate, "error rate (architecture 13.3: below 0.1 %)")
	assert.LessOrEqual(t, float64(dropped), float64(len(samples))*0.001, "dropped requests")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

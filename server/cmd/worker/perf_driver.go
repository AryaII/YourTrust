package main

// Agent D (a3): the Go load driver of NFR-PERF, for a machine without k6 (the agent sandbox). The same scenarios
// (perf/config.json), the same seed file and the same request variants as perf/lib.js (TestNfrPerf_MixesAreConsistent
// keeps the lists equal), sent as an open model at a fixed rate with the standard library. Two callers: the baseline
// test (perf_baseline_integration_test.go) and `worker perf-compare` (perf_compare.go). Its percentiles are
// nearest-rank; k6 interpolates, so on few samples the two differ slightly.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type perfSample struct {
	route   string
	variant string
	status  int // -1: no answer (connection refused, timeout)
	ms      float64
}

// ok is the success of a sample: the routes of the scenarios answer 200 or 201.
func (s perfSample) ok() bool { return s.status == http.StatusOK || s.status == http.StatusCreated }

// perfDriver builds the requests of perf/lib.js request() from the seed file.
type perfDriver struct {
	cfg  perfConfig
	seed perfSeedFile
	base string
	http *http.Client
	seq  atomic.Int64
}

func newPerfDriver(cfg perfConfig, seed perfSeedFile, base string, maxInFlight int) *perfDriver {
	return &perfDriver{cfg: cfg, seed: seed, base: strings.TrimRight(base, "/"), http: &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{MaxIdleConns: maxInFlight, MaxIdleConnsPerHost: maxInFlight, IdleConnTimeout: time.Minute},
	}}
}

// perfRandN and perfRandFloat pick the load's users, claims, values and mix entries: a workload, not security.
func perfRandN(n int) int    { return rand.IntN(n) }   //nolint:gosec // a workload, not security
func perfRandFloat() float64 { return rand.Float64() } //nolint:gosec // a workload, not security

func (d *perfDriver) voter() perfUser {
	return d.seed.Users[d.seed.Authors+perfRandN(len(d.seed.Users)-d.seed.Authors)]
}

func (d *perfDriver) claim() perfClaim { return d.seed.Claims[perfRandN(len(d.seed.Claims))] }

func (d *perfDriver) key() string {
	return fmt.Sprintf("go-%d-%d", time.Now().UnixNano(), d.seq.Add(1))
}

// perfVariants are the request variants build knows, "route/variant" (perf/lib.js request()).
var perfVariants = []string{"lookupClaims/hit", "lookupClaims/miss", "getClaim/guest", "getClaim/user", "getHotClaims/guest",
	"searchClaims/guest", "castVote/like", "castVote/credibility", "createComment/user"}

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
		query = "page=" + strconv.Itoa(1+perfRandN(5))
	case "searchClaims/guest":
		query = "q=" + url.QueryEscape(d.seed.SearchTerms[perfRandN(len(d.seed.SearchTerms))]) + "&page=1"
	case "castVote/like":
		path, token, key = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token, d.key()
		body = map[string]any{"kind": "like", "value": []string{"like", "dislike"}[perfRandN(2)]}
	case "castVote/credibility":
		path, token, key = strings.Replace(path, "{claim_id}", d.claim().ID, 1), d.voter().Token, d.key()
		body = map[string]any{"kind": "credibility", "value": []string{"credible", "partly_credible", "not_credible"}[perfRandN(3)]}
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

// perfLoad is one measured run of the driver.
type perfLoad struct {
	Offered float64       // the rate asked for, requests per second
	Samples []perfSample  // the measured requests (the warm-up is not in it)
	Dropped int           // requests not sent because every connection was busy (k6 dropped_iterations)
	Elapsed time.Duration // from the first measured request until the last answer
}

// run sends mix at qps: warmup seconds that are not recorded, then measure() is called, then seconds that are.
// maxInFlight bounds the open requests; a request that finds them all busy is dropped and counted.
func (d *perfDriver) run(ctx context.Context, mix []perfMixEntry, qps float64, warmup, seconds, maxInFlight int, measure func()) perfLoad {
	var total float64
	for _, e := range mix {
		total += e.Weight
	}
	pick := func() string {
		x := perfRandFloat() * total
		for _, e := range mix {
			if x -= e.Weight; x < 0 {
				return e.name()
			}
		}
		return mix[len(mix)-1].name()
	}
	sem := make(chan struct{}, maxInFlight)
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = perfLoad{Offered: qps}
	)
	send := func(secs int, record bool) {
		n := int(qps * float64(secs))
		interval := time.Duration(float64(time.Second) / qps)
		start := time.Now()
		for i := range n {
			if ctx.Err() != nil {
				break
			}
			if wait := time.Until(start.Add(time.Duration(i) * interval)); wait > 0 {
				time.Sleep(wait)
			}
			select {
			case sem <- struct{}{}:
			default:
				if record {
					out.Dropped++ // every connection is busy: the rate is not being offered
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
					out.Samples = append(out.Samples, s)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}
	send(warmup, false)
	if measure != nil {
		measure()
	}
	began := time.Now()
	send(seconds, true)
	out.Elapsed = time.Since(began)
	return out
}

// perfStat is the route fields of docs/conventions.md §15 for one group of samples (a route or a variant).
type perfStat struct {
	Name     string
	Count    int
	Errors   int
	ByStatus map[int]int // the failed requests by status; -1 = no answer
	QPS      float64     // achieved: answered requests per measured second
	P50      float64
	P95      float64
	P99      float64
	Max      float64
}

// ErrorRate is Errors / Count.
func (s perfStat) ErrorRate() float64 {
	if s.Count == 0 {
		return 0
	}
	return float64(s.Errors) / float64(s.Count)
}

// Statuses prints ByStatus as "429×3 503×1" in status order, "-" when there is none.
func (s perfStat) Statuses() string {
	if len(s.ByStatus) == 0 {
		return "-"
	}
	keys := make([]int, 0, len(s.ByStatus))
	for k := range s.ByStatus {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		name := strconv.Itoa(k)
		if k < 0 {
			name = "no answer"
		}
		parts[i] = fmt.Sprintf("%s×%d", name, s.ByStatus[k])
	}
	return strings.Join(parts, " ")
}

// perfStats groups samples by key (route or variant) and adds a last group "all"; elapsed gives the achieved rate.
func perfStats(samples []perfSample, elapsed time.Duration, key func(perfSample) string) []perfStat {
	groups := map[string][]perfSample{}
	for _, s := range samples {
		groups[key(s)] = append(groups[key(s)], s)
	}
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]perfStat, 0, len(names)+1)
	for _, n := range names {
		out = append(out, perfStatOf(n, groups[n], elapsed))
	}
	return append(out, perfStatOf("all", samples, elapsed))
}

func perfStatOf(name string, samples []perfSample, elapsed time.Duration) perfStat {
	st := perfStat{Name: name, Count: len(samples), ByStatus: map[int]int{}}
	ms := make([]float64, 0, len(samples))
	for _, s := range samples {
		ms = append(ms, s.ms)
		if !s.ok() {
			st.Errors++
			st.ByStatus[s.status]++
		}
	}
	slices.Sort(ms)
	st.P50, st.P95, st.P99 = percentile(ms, 50), percentile(ms, 95), percentile(ms, 99)
	if len(ms) > 0 {
		st.Max = ms[len(ms)-1]
	}
	if elapsed > 0 {
		st.QPS = float64(st.Count-st.ByStatus[-1]) / elapsed.Seconds()
	}
	return st
}

// percentile is the nearest-rank percentile of sorted values: the smallest value with at least p % of the values at
// or below it. 0 for no values.
func percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	rank := int(math.Ceil(p/100*float64(n) - 1e-9)) // 1-based; the epsilon keeps 0.99×100 at 99
	return sorted[min(max(rank, 1), n)-1]
}

// median of values (any order; not changed): the middle value, or the mean of the two middle values. 0 for none.
func median(values []float64) float64 {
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

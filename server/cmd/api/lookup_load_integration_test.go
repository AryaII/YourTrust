//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// The lookup miss at the owner's large seed (S1 rerun 2027-01-01): a measurement, not a check. It runs only with
// YT_PERF_LOOKUP_LOAD=1 on your own namespace, with nothing else running there. It deletes its rows at the end; the
// Redis entries the run wrote (similar answers, bindings, claim pages) end with their TTL, and at the start it clears
// every yt:<ns>:lookup:* and yt:<ns>:claim:* key of the namespace, not only its own.
//
// It inserts YT_PERF_LOOKUP_ROWS (default 100 000) claims whose titles have the shape of the large perf seed
// (server/cmd/worker/seed_perf_large.go: "[压测] L000123 号：网传<place><term><suffix>", 400 topics), committed, so
// other connections see them, and deletes them at the end (and at the start, after an interrupted run). Then:
//
//  1. SimilarClaims alone (claim.LookupReader.Similar, one chunk as S1's miss sends): 1 caller, then 24 callers in a
//     closed loop on a pool of 24, YT_PERF_LOOKUP_SECONDS each.
//  2. The route mix on the production wiring (newEngine, a pool of 24 as the owner's server): lookup misses (a new URL,
//     a topic as the title, as perf/lib.js lookupClaims/miss) at YT_PERF_LOOKUP_MISS_QPS (default 600, S1's rate at
//     2 000 QPS), lookup hits at 200 and getClaim as a guest at 300, open loop, each request with a 2 s deadline, for
//     YT_PERF_LOOKUP_SECONDS (default 20). The route caches of this namespace (yt:<ns>:lookup:*, yt:<ns>:claim:*) are
//     cleared first, so every run starts cold. YT_PERF_LOOKUP_UNIQUE=1 gives every miss a title of its own, so no miss
//     is a similar-cache hit and the gate is full most of the time. The codes count "200u" apart: 200 with
//     similar_unavailable (CI-B-036 (1)).
//
// The same file runs on the tree before the change (an export of the base commit, as make perf-compare does): it only
// uses what both have.
func TestNfrPerf_LookupMissLoad_Integration(t *testing.T) {
	if os.Getenv("YT_PERF_LOOKUP_LOAD") != "1" {
		t.Skip("measurement: YT_PERF_LOOKUP_LOAD=1 on your own namespace only")
	}
	rows := envInt("YT_PERF_LOOKUP_ROWS", 100000)
	seconds := envInt("YT_PERF_LOOKUP_SECONDS", 20)
	missQPS := envInt("YT_PERF_LOOKUP_MISS_QPS", 600)
	unique := os.Getenv("YT_PERF_LOOKUP_UNIQUE") == "1" // every miss a title of its own: no similar-cache hit
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 24
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	require.NotNil(t, rdb, "the route caches need Redis")

	const idPrefix, user = "7ZZD", "7ZZD0000000000000000000R01" // valid ULIDs (getClaim refuses others with 404)
	cleanup := func() {
		defer func(s time.Time) { t.Logf("cleanup %v", time.Since(s).Round(time.Millisecond)) }(time.Now())
		_, err := pool.Exec(ctx, `DELETE FROM claim_sources WHERE claim_id LIKE '7ZZD%'`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `DELETE FROM claims WHERE id LIKE '7ZZD%'`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, user)
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)
	_, err = pool.Exec(ctx, `INSERT INTO users (id, nickname, email, created_at, updated_at) VALUES ($1, 'lookupload1', 'lookupload1@example.org', now(), now())`, user)
	require.NoError(t, err)
	places := []string{"北京", "上海", "广州", "深圳", "成都", "杭州", "武汉", "西安", "南京", "重庆"}
	terms := []string{"自来水", "疫苗", "地铁", "高考", "退休金", "台风", "外卖", "芯片"}
	suffixes := []string{"价格明天起上涨三成", "被检出含有有害物质", "将在下个月全面停运", "相关政策今年起全部取消", "统计数据被人为修改过"}
	topic := func(i int) string {
		return "网传" + places[(i/len(terms))%len(places)] + terms[i%len(terms)] + suffixes[(i/(len(terms)*len(places)))%len(suffixes)]
	}
	start := time.Now()
	_, err = pool.Exec(ctx, `
INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
SELECT '7ZZD' || lpad(g::text, 22, '0'),
       '[压测] L' || lpad(g::text, 6, '0') || ' 号：网传'
         || (ARRAY['北京', '上海', '广州', '深圳', '成都', '杭州', '武汉', '西安', '南京', '重庆'])[(g / 8) % 10 + 1]
         || (ARRAY['自来水', '疫苗', '地铁', '高考', '退休金', '台风', '外卖', '芯片'])[g % 8 + 1]
         || (ARRAY['价格明天起上涨三成', '被检出含有有害物质', '将在下个月全面停运', '相关政策今年起全部取消',
                   '统计数据被人为修改过'])[(g / 80) % 5 + 1],
       'health', $2, g % 997, now() - make_interval(hours => g % 2160), now()
FROM generate_series(0, $1::int - 1) g`, rows, user)
	require.NoError(t, err)
	hitN := min(rows, 2000)
	_, err = pool.Exec(ctx, `
INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by)
SELECT '7ZZD' || lpad(g::text, 22, '0'), '7ZZD' || lpad(g::text, 22, '0'),
       encode(sha256(convert_to('https://perf.yourtrust.test/loadtest/' || g, 'UTF8')), 'hex'),
       'https://perf.yourtrust.test/loadtest/' || g, $2
FROM generate_series(0, $1::int - 1) g`, hitN, user)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE claims`)
	require.NoError(t, err)
	var total int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM claims`).Scan(&total))
	t.Logf("seeded %d claims (table: %d) in %v", rows, total, time.Since(start).Round(time.Millisecond))
	claimID := func(i int) string { return idPrefix + fmt.Sprintf("%022d", i) }
	// The hit's URL must hash as lookup.NormalizeURL does; read the stored form back through it.
	hitURL := func(i int) string { return "https://perf.yourtrust.test/loadtest/" + strconv.Itoa(i) }
	nu, err := lookup.NormalizeURL(hitURL(1), nil)
	require.NoError(t, err)
	var bound int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM claim_sources WHERE url_hash = $1`, nu.URLHash).Scan(&bound))
	if bound == 0 { // the normalised form differs from the raw one: rewrite the hashes with it
		for i := 0; i < hitN; i++ {
			u, err := lookup.NormalizeURL(hitURL(i), nil)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, `UPDATE claim_sources SET url_hash = $1, url = $2 WHERE id = $3`, u.URLHash, u.URL, claimID(i))
			require.NoError(t, err)
		}
	}

	// 1. SimilarClaims alone (with the counters of the candidates, as cmd/api wires it).
	reader := claim.LookupReader{Pool: pool, Counts: claim.SummaryCounts{Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}, Votes: claimVotes{}}}
	for _, callers := range []int{1, 24} {
		var mu sync.Mutex
		var lat []time.Duration
		var errs atomic.Int64
		deadline := time.Now().Add(time.Duration(seconds) * time.Second)
		var wg sync.WaitGroup
		for w := range callers {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := w; time.Now().Before(deadline); i += callers {
					s := time.Now()
					_, err := reader.Similar(ctx, lookup.SimilarQuery{TitleChunks: []string{topic(i % 400)}, Threshold: 0.3, Limit: 5})
					d := time.Since(s)
					if err != nil {
						errs.Add(1)
						continue
					}
					mu.Lock()
					lat = append(lat, d)
					mu.Unlock()
				}
			}(w)
		}
		wg.Wait()
		p50, p99 := pct(lat, 50), pct(lat, 99)
		t.Logf("SimilarClaims, %2d callers: %d done in %d s = %.1f/s, P50 %v, P99 %v, errors %d", callers, len(lat),
			seconds, float64(len(lat))/float64(seconds), p50, p99, errs.Load())
	}

	// 2. The route mix.
	var keys []string
	for _, pattern := range []string{n.RedisKey("lookup", "*"), n.RedisKey("claim", "*")} {
		iter := rdb.Scan(ctx, 0, pattern, 1000).Iterator()
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		require.NoError(t, iter.Err())
	}
	for i := 0; i < len(keys); i += 500 {
		require.NoError(t, rdb.Unlink(ctx, keys[i:min(i+500, len(keys))]...).Err())
	}
	t.Logf("route caches cleared: %d keys", len(keys))
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{})
	type route struct {
		name string
		qps  int
		req  func(i int) *http.Request
	}
	post := func(v map[string]any) *http.Request {
		b, _ := json.Marshal(v)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup", strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	var seq atomic.Int64
	routes := []route{
		{"lookupClaims/miss", missQPS, func(i int) *http.Request {
			k := seq.Add(1)
			title := topic((i * 7919) % 400)
			if unique {
				title = fmt.Sprintf("%s 第%d条", title, k)
			}
			return post(map[string]any{"url": fmt.Sprintf("https://perf.yourtrust.test/miss/%d-%d", k, i),
				"domain_hash": "0123456789abcdef", "title": title})
		}},
		{"lookupClaims/hit", 200, func(i int) *http.Request {
			return post(map[string]any{"url": hitURL((i * 7919) % hitN), "domain_hash": "0123456789abcdef", "title": "x"})
		}},
		{"getClaim/guest", 300, func(i int) *http.Request {
			return httptest.NewRequest(http.MethodGet, "/api/v1/claims/"+claimID((i*104729)%rows), nil)
		}},
	}
	type result struct {
		mu      sync.Mutex
		lat     []time.Duration
		codes   map[string]int // "200", "503"…; "200u": 200 with similar_unavailable (CI-B-036 (1))
		late    map[string]int // codes of the requests sent in the second half of the run (caches warm)
		dropped atomic.Int64
	}
	results := make([]*result, len(routes))
	var all sync.WaitGroup
	begin := time.Now()
	stop, half := begin.Add(time.Duration(seconds)*time.Second), begin.Add(time.Duration(seconds)*time.Second/2)
	for ri, r := range routes {
		res := &result{codes: map[string]int{}, late: map[string]int{}}
		results[ri] = res
		all.Add(1)
		go func() {
			defer all.Done()
			inflight := make(chan struct{}, 400) // like k6's VUs: beyond them an iteration is dropped
			tick := time.NewTicker(time.Second / time.Duration(r.qps))
			defer tick.Stop()
			var wg sync.WaitGroup
			for i := 0; time.Now().Before(stop); i++ {
				<-tick.C
				select {
				case inflight <- struct{}{}:
				default:
					res.dropped.Add(1)
					continue
				}
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					defer func() { <-inflight }()
					rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
					defer cancel()
					req := r.req(i).WithContext(rctx)
					w := httptest.NewRecorder()
					s := time.Now()
					e.ServeHTTP(w, req)
					d := time.Since(s)
					code := strconv.Itoa(w.Code)
					if w.Code == http.StatusOK && strings.Contains(w.Body.String(), `"similar_unavailable":true`) {
						code += "u"
					}
					res.mu.Lock()
					res.lat = append(res.lat, d)
					res.codes[code]++
					if s.After(half) {
						res.late[code]++
					}
					res.mu.Unlock()
				}(i)
			}
			wg.Wait()
		}()
	}
	all.Wait()
	for ri, r := range routes {
		res := results[ri]
		t.Logf("%-18s offered %4d/s: %6d answered, codes %v (second half %v), dropped %d, P50 %v, P99 %v", r.name, r.qps,
			len(res.lat), res.codes, res.late, res.dropped.Load(), pct(res.lat, 50), pct(res.lat, 99))
	}
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}

func pct(d []time.Duration, p int) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	return s[min(len(s)-1, len(s)*p/100)].Round(100 * time.Microsecond)
}

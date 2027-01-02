//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-PL-1 page lookup on the production wiring (wire): claim.LookupReader over PostgreSQL (claim_sources, claims,
// pg_trgm), the Redis cache of bindings, config_params read through platform/params. Titles carry a unique marker,
// because other tests share the database and similar-claim results are global.

type lookupEnv struct {
	t    *testing.T
	pool *pgxpool.Pool
	rdb  *goredis.Client
	ns   ns.NS
	e    http.Handler
	user string
}

func newLookupEnv(t *testing.T, pool *pgxpool.Pool) *lookupEnv {
	t.Helper()
	if pool == nil {
		pool = testenv.PG(t)
	}
	rdb, n := testenv.Redis(t)
	return &lookupEnv{
		t: t, pool: pool, rdb: rdb, ns: n, user: testenv.NewUser(t, pool, "human"),
		e: newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{}),
	}
}

// claim inserts a claim with this title and hot_score (claims belongs to module claim; tests write rows directly).
func (l *lookupEnv) claim(title string, hot float64, folded bool) string {
	l.t.Helper()
	id, status := ids.NewULID(), "normal"
	if folded {
		status = "folded"
	}
	_, err := l.pool.Exec(context.Background(),
		`INSERT INTO claims (id, title, domain, creator_id, status, hot_score) VALUES ($1, $2, 'health'::yt_domain, $3, $4, $5)`,
		id, title, l.user, status, hot)
	require.NoError(l.t, err)
	return id
}

// bind writes a claim_sources row for the normalised form of rawURL and returns that form.
func (l *lookupEnv) bind(claimID, rawURL string) lookup.NormalizedURL {
	l.t.Helper()
	n, err := lookup.NormalizeURL(rawURL, nil)
	require.NoError(l.t, err)
	_, err = l.pool.Exec(context.Background(),
		`INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by) VALUES ($1, $2, $3, $4, $5)`,
		ids.NewULID(), claimID, n.URLHash, n.URL, l.user)
	require.NoError(l.t, err)
	return n
}

func (l *lookupEnv) post(path string, v any, authz string) *httptest.ResponseRecorder {
	b, err := json.Marshal(v)
	require.NoError(l.t, err)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	l.e.ServeHTTP(w, req)
	return w
}

func (l *lookupEnv) lookup(v map[string]any) oapi.LookupResponse {
	l.t.Helper()
	if _, ok := v["domain_hash"]; !ok {
		v["domain_hash"] = "0123456789abcdef"
	}
	w := l.post("/api/v1/claims/lookup", v, "")
	require.Equal(l.t, http.StatusOK, w.Code, w.Body.String())
	var r oapi.LookupResponse
	require.NoError(l.t, json.Unmarshal(w.Body.Bytes(), &r))
	return r
}

func claimIDs(cs []oapi.ClaimSummary) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Id)
	}
	return out
}

func candidateIDs(cs []oapi.LookupCandidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Claim.Id)
	}
	return out
}

// marker returns a unique Latin tag; trigrams of it occur in no other test's titles.
func marker() string { return "m" + strings.ToLower(ids.NewULID()[14:]) }

// TestFR_PL_1_ExactMatch_Integration: a URL written differently (www., tracking parameters, fragment, trailing
// slash) finds the claims bound to its normalised form, hottest 3 first; folded ones are left out (E26).
func TestFR_PL_1_ExactMatch_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	page := "https://news.example.com/" + m + "/story?id=7"
	a, b, c, d := l.claim("说法甲 "+m, 5, false), l.claim("说法乙 "+m, 9, false), l.claim("说法丙 "+m, 1, false), l.claim("说法丁 "+m, 7, false)
	folded := l.claim("已折叠 "+m, 100, true)
	var n lookup.NormalizedURL
	for _, id := range []string{a, b, c, d, folded} {
		n = l.bind(id, page)
	}
	r := l.lookup(map[string]any{"url": "https://WWW.news.example.com/" + m + "/story/?utm_source=wx&id=7&spm=1#comments", "title": "无关标题"})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Equal(t, []string{b, d, a}, claimIDs(r.Exact), "hottest 3, folded omitted")
	require.Empty(t, r.Candidates)
	require.True(t, r.CanCreate)
	require.Equal(t, n.URLHash, *r.UrlHash)
}

// TestFR_PL_1_E26_ManyFoldedBindings_Integration: a URL with more bindings than lookup.MaxBoundIDs, the oldest
// MaxBoundIDs of them folded, still finds its unfolded claim (the capped id list puts unfolded, hot claims first).
func TestFR_PL_1_E26_ManyFoldedBindings_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	page := "https://news.example.com/many/" + m
	for i := range lookup.MaxBoundIDs {
		l.bind(l.claim(fmt.Sprintf("折叠 %d %s", i, m), 100, true), page)
	}
	normal := l.claim("仍可见 "+m, 0, false)
	l.bind(normal, page)
	r := l.lookup(map[string]any{"url": page})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Equal(t, []string{normal}, claimIDs(r.Exact))
}

// TestFR_PL_1_E26_AllFoldedIsMiss_Integration: when every claim bound to the URL is folded, the lookup is a miss and
// the similar step runs; the folded claim is not among the candidates even though its title matches best.
func TestFR_PL_1_E26_AllFoldedIsMiss_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	title := "网传某地自来水含有致癌物 " + m
	folded := l.claim(title, 50, true)
	normal := l.claim(title+" 官方回应", 1, false)
	l.bind(folded, "https://news.example.com/"+m)
	r := l.lookup(map[string]any{"url": "https://news.example.com/" + m, "title": title})
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Empty(t, r.Exact)
	require.Contains(t, candidateIDs(r.Candidates), normal)
	require.NotContains(t, candidateIDs(r.Candidates), folded)
}

// TestFR_PL_1_RelatedByTitleAndSnippet_Integration: without a URL (E12, E24) the page title (with a site suffix)
// and a sentence of the snippet find their claims through pg_trgm; candidates are at least the threshold (0.3),
// best first, ranked 1..n, at most 5.
func TestFR_PL_1_RelatedByTitleAndSnippet_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	byTitle := l.claim("接种疫苗会导致自闭症 "+m, 0, false)
	bySnippet := l.claim("某市下周起全面停止供水 "+m, 0, false)
	r := l.lookup(map[string]any{
		"title":   "接种疫苗会导致自闭症 " + m + "？专家辟谣 - 新浪新闻",
		"snippet": "据报道，相关说法在网上流传。另有消息称某市下周起全面停止供水 " + m + "，官方尚未回应。",
	})
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Nil(t, r.UrlHash)
	got := candidateIDs(r.Candidates)
	require.Contains(t, got, byTitle)
	require.Contains(t, got, bySnippet)
	require.LessOrEqual(t, len(r.Candidates), lookup.MaxCandidates)
	basis := map[string]oapi.LookupCandidateBasis{}
	for i, c := range r.Candidates {
		require.Equal(t, i+1, c.Rank)
		require.GreaterOrEqual(t, c.Similarity, float32(0.3))
		if i > 0 {
			require.LessOrEqual(t, c.Similarity, r.Candidates[i-1].Similarity)
		}
		basis[c.Claim.Id] = c.Basis
	}
	require.Equal(t, oapi.Title, basis[byTitle], "basis: the part the best similarity came from (CI-B-008 (1))")
	require.Equal(t, oapi.Snippet, basis[bySnippet])
}

// TestFR_PL_1_E29_BelowThresholdIsNone_Integration: a page whose title shares too little with every claim is none,
// even though some claim is weakly similar to it.
func TestFR_PL_1_E29_BelowThresholdIsNone_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	weak := l.claim("关于城市交通拥堵治理的长期规划讨论 "+m, 0, false)
	var sim float64
	require.NoError(t, l.pool.QueryRow(context.Background(), `SELECT similarity($1, $2)`, "关于城市交通拥堵治理的长期规划讨论 "+m, "城市交通拥堵").Scan(&sim))
	require.Greater(t, sim, 0.0)
	require.Less(t, sim, 0.3, "the probe must be weakly similar, under the threshold")
	r := l.lookup(map[string]any{"title": "城市交通拥堵"})
	require.NotContains(t, candidateIDs(r.Candidates), weak)
	r = l.lookup(map[string]any{"title": "完全无关 " + marker() + marker()})
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
	require.Empty(t, r.Candidates)
	require.True(t, r.CanCreate)
}

// TestFR_PL_1_E25_URLOnly_Integration: a page with no title and no text that is not bound is none.
func TestFR_PL_1_E25_URLOnly_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	r := l.lookup(map[string]any{"url": "https://blank.example.com/" + marker()})
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
	require.Empty(t, r.Exact)
	require.Empty(t, r.Candidates)
	require.True(t, r.CanCreate)
}

// TestFR_PL_1_CacheAndNewBinding_Integration: a miss is cached for 60 s ±10% and a hit for 10 min ±10%; creating a
// claim with this source_url deletes the cache entry after commit, so the next lookup finds it at once.
func TestFR_PL_1_CacheAndNewBinding_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	page := "https://news.example.com/cache/" + m
	n, err := lookup.NormalizeURL(page, nil)
	require.NoError(t, err)
	key := lookup.CacheKey(l.ns, n.URLHash)
	ctx := context.Background()

	require.Equal(t, oapi.LookupResponseResultTypeNone, l.lookup(map[string]any{"url": page}).ResultType)
	ttl, err := l.rdb.TTL(ctx, key).Result()
	require.NoError(t, err)
	require.True(t, ttl > 50*time.Second && ttl <= 66*time.Second, "empty result TTL %v", ttl)

	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clock.Real{}}
	pair, err := tok.Issue(l.user, "human", 0, time.Hour)
	require.NoError(t, err)
	w := l.post("/api/v1/claims", map[string]any{"title": "缓存测试说法 " + m, "domain": "health", "source_url": page + "?utm_source=x"}, "Bearer "+pair.Access)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))

	r := l.lookup(map[string]any{"url": page})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType, "the empty cache entry was deleted after commit")
	require.Equal(t, []string{created.Claim.Id}, claimIDs(r.Exact))
	ttl, err = l.rdb.TTL(ctx, key).Result()
	require.NoError(t, err)
	require.True(t, ttl > 530*time.Second && ttl <= 660*time.Second, "hit TTL %v", ttl)

	// Folding is not a binding change: the cached id list stays, and PostgreSQL decides what is shown (E26).
	_, err = l.pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, created.Claim.Id)
	require.NoError(t, err)
	require.Equal(t, oapi.LookupResponseResultTypeNone, l.lookup(map[string]any{"url": page}).ResultType)
}

// TestFR_PL_1_SimilarCacheNewClaim_Integration (S1 rerun 2027-01-01): the similar answer of a page is cached, and a
// claim created through createClaim shows on the next lookup of that page at once: createClaim makes every cached
// similar answer a miss after its commit (lookup.ForgetSimilar). A claim written without createClaim (a direct
// insert, as a seed does) is not seen until the entry ends, which shows the entry was really used.
func TestFR_PL_1_SimilarCacheNewClaim_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	title := "相似缓存测试 " + m // the marker's trigrams are in no other title of the shared database
	page := map[string]any{"url": "https://news.example.com/similar/" + m, "title": title}
	require.Equal(t, oapi.LookupResponseResultTypeNone, l.lookup(page).ResultType)

	direct := l.claim(title, 1, false) // not through createClaim: no invalidation
	require.Equal(t, oapi.LookupResponseResultTypeNone, l.lookup(page).ResultType, "the cached empty answer is used")

	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clock.Real{}}
	pair, err := tok.Issue(l.user, "human", 0, time.Hour)
	require.NoError(t, err)
	w := l.post("/api/v1/claims", map[string]any{"title": title + "了", "domain": "health"}, "Bearer "+pair.Access)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))

	r := l.lookup(page)
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType, "createClaim invalidated the cached answer")
	require.ElementsMatch(t, []string{direct, created.Claim.Id}, candidateIDs(r.Candidates))
}

// TestFR_PL_1_E13_RedisDown_Integration: Redis refusing every call does not stop the lookup; it answers from
// PostgreSQL.
func TestFR_PL_1_E13_RedisDown_Integration(t *testing.T) {
	pool := testenv.PG(t)
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = dead.Close() })
	l := newLookupEnv(t, pool)
	l.e = newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, dead, l.ns, clock.Real{})
	m := marker()
	id := l.claim("Redis 故障时的说法 "+m, 0, false)
	l.bind(id, "https://news.example.com/redis/"+m)
	r := l.lookup(map[string]any{"url": "https://news.example.com/redis/" + m})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Equal(t, []string{id}, claimIDs(r.Exact))
}

// TestFR_PL_1_E13_DatabaseDown_Integration: with PostgreSQL unreachable the lookup answers 503 SERVICE_UNAVAILABLE
// within the lookup timeout (the side panel shows 暂时无法查询).
func TestFR_PL_1_E13_DatabaseDown_Integration(t *testing.T) {
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	pool.Close() // every acquire now fails
	rdb, n := testenv.Redis(t)
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup",
		strings.NewReader(`{"domain_hash":"0123456789abcdef","url":"https://example.com/`+marker()+`","title":"标题"}`))
	w := httptest.NewRecorder()
	start := time.Now()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Less(t, time.Since(start), lookup.DefaultTimeout+time.Second)
	require.Contains(t, w.Body.String(), string(oapi.SERVICEUNAVAILABLE))
}

// TestFR_PL_1_PoolOfTwo_Integration (AGENTS.md §8): with a pool of 2 connections, 12 concurrent lookups (6 exact,
// 6 through the similar step, which opens a read-only transaction) all finish; a second connection taken while a
// transaction is open would deadlock here. The exact ones answer 200. The similar ones have six different snippets,
// so six queries against lookup.MaxSimilarQueries (4) places: each answers 200, with its candidates or, when it found
// the gate full, with similar_unavailable=true (CI-B-036 (1)); at least MaxSimilarQueries of them have candidates.
func TestFR_PL_1_PoolOfTwo_Integration(t *testing.T) {
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	l := newLookupEnv(t, pool)
	m := marker()
	id := l.claim("连接池测试说法 "+m, 0, false)
	l.bind(id, "https://news.example.com/pool/"+m)

	done := make(chan string, 12)
	for i := range 12 {
		go func(i int) {
			v := map[string]any{"domain_hash": "0123456789abcdef", "url": "https://news.example.com/pool/" + m}
			if i%2 == 1 {
				v = map[string]any{"domain_hash": "0123456789abcdef", "title": "连接池测试说法 " + m, "snippet": fmt.Sprintf("第 %d 段正文，连接池测试说法 %s。", i, m)}
			}
			w := l.post("/api/v1/claims/lookup", v, "")
			kind := "exact"
			if i%2 == 1 {
				kind = "similar"
			}
			if strings.Contains(w.Body.String(), `"similar_unavailable":true`) {
				kind += "-unavailable"
			}
			done <- fmt.Sprintf("%s %d %s", kind, w.Code, w.Body.String()[:min(len(w.Body.String()), 40)])
		}(i)
	}
	timeout := time.After(20 * time.Second)
	similarOK := 0
	for range 12 {
		select {
		case s := <-done:
			switch {
			case strings.HasPrefix(s, "exact 200 "):
			case strings.HasPrefix(s, "similar 200 "):
				similarOK++
			case strings.HasPrefix(s, "similar-unavailable 200 "):
			default:
				t.Fatalf("unexpected answer: %s", s)
			}
		case <-timeout:
			t.Fatal("deadlock on a pool of 2 connections")
		}
	}
	require.GreaterOrEqual(t, similarOK, min(6, lookup.MaxSimilarQueries))
}

package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// fakeClaims is an in-memory lookup.Claims that records what it was asked.
type fakeClaims struct {
	mu      sync.Mutex
	bound   map[string][]string          // url_hash → claim ids
	claims  map[string]oapi.ClaimSummary // id → claim (Status folded is left out by Summaries)
	similar []Candidate
	err     error
	block   bool // wait for the context to end (a hung database)
	// blockSimilar: only Similar waits for the context to end (a slow similarity query on a healthy database)
	blockSimilar bool
	boundN       int
	similarN     int
	lastQ        SimilarQuery
}

func (f *fakeClaims) wait(ctx context.Context) error {
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func (f *fakeClaims) BoundClaimIDs(ctx context.Context, urlHash string) ([]string, error) {
	f.mu.Lock()
	f.boundN++
	f.mu.Unlock()
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.bound[urlHash], nil
}

func (f *fakeClaims) Summaries(ctx context.Context, ids []string, limit int) ([]oapi.ClaimSummary, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	var out []oapi.ClaimSummary
	for _, id := range ids {
		if c, ok := f.claims[id]; ok && c.Status == oapi.ClaimSummaryStatusNormal && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeClaims) Similar(ctx context.Context, q SimilarQuery) ([]Candidate, error) {
	f.mu.Lock()
	f.similarN++
	f.lastQ = q
	f.mu.Unlock()
	if f.blockSimilar {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	return f.similar, nil
}

type staticConfig struct{ cfg Config }

func (s staticConfig) Load(context.Context) (Config, error) { return s.cfg.normalized() }

func summaryOf(title string, folded bool) oapi.ClaimSummary {
	st := oapi.ClaimSummaryStatusNormal
	if folded {
		st = oapi.ClaimSummaryStatusFolded
	}
	return oapi.ClaimSummary{Id: ids.NewULID(), Title: title, Domain: "health", Status: st, VerdictState: "no_verdict", CreatedAt: time.Now().UTC()}
}

type harness struct {
	e      http.Handler
	claims *fakeClaims
	logs   *bytes.Buffer
}

func newHarness(t *testing.T, f *fakeClaims, cfg Config, rdb *goredis.Client) *harness {
	t.Helper()
	logs := &bytes.Buffer{}
	log := logging.NewTo(logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Redis: rdb, Gates: authtest.Gates(&authtest.Accounts{}), Log: log, Claims: f,
		Config: staticConfig{cfg: cfg}, Timeout: 300 * time.Millisecond,
	})})
	return &harness{e: e, claims: f, logs: logs}
}

func (h *harness) post(body, authz string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) oapi.LookupResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var r oapi.LookupResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
	// required fields are always present, never null (LookupResponse.required)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	for _, k := range []string{"result_type", "exact", "candidates", "can_create", "url_hash"} {
		require.Contains(t, raw, k)
	}
	require.NotEqual(t, "null", string(raw["exact"]))
	require.NotEqual(t, "null", string(raw["candidates"]))
	return r
}

var defaultCfg = Config{Threshold: 0.3, MaxCandidates: 5}

func body(t *testing.T, v map[string]any) string {
	t.Helper()
	if _, ok := v["domain_hash"]; !ok {
		v["domain_hash"] = "0123456789abcdef"
	}
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func mustNorm(t *testing.T, raw string) NormalizedURL {
	t.Helper()
	n, err := NormalizeURL(raw, nil)
	require.NoError(t, err)
	return n
}

// TestFR_PL_1_ExactMatch: a URL bound to claims answers exact with the hottest 3 (the fake returns them in order),
// url_hash of the normalised URL, can_create true, no candidates; the similar step is never asked.
func TestFR_PL_1_ExactMatch(t *testing.T) {
	n := mustNorm(t, "https://news.example.com/a/1")
	f := &fakeClaims{bound: map[string][]string{}, claims: map[string]oapi.ClaimSummary{}}
	var want []oapi.ClaimSummary
	for i := range 4 {
		c := summaryOf("说法", false)
		f.claims[c.Id] = c
		f.bound[n.URLHash] = append(f.bound[n.URLHash], c.Id)
		if i < MaxExact {
			want = append(want, c)
		}
	}
	h := newHarness(t, f, defaultCfg, nil)
	r := decode(t, h.post(body(t, map[string]any{"url": "https://www.news.example.com/a/1/?utm_source=x#top", "title": "说法"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Len(t, r.Exact, MaxExact)
	require.Equal(t, want[0].Id, r.Exact[0].Id)
	require.Empty(t, r.Candidates)
	require.True(t, r.CanCreate)
	require.NotNil(t, r.UrlHash)
	require.Equal(t, n.URLHash, *r.UrlHash)
	require.Zero(t, f.similarN)
}

// TestFR_PL_1_E26_FoldedExactOmitted: folded claims are left out of the exact list; when every bound claim is folded
// the lookup is a miss and goes on to the similar step.
func TestFR_PL_1_E26_FoldedExactOmitted(t *testing.T) {
	n := mustNorm(t, "https://news.example.com/a/2")
	folded, normal := summaryOf("被折叠", true), summaryOf("正常", false)
	f := &fakeClaims{
		bound:  map[string][]string{n.URLHash: {folded.Id, normal.Id}},
		claims: map[string]oapi.ClaimSummary{folded.Id: folded, normal.Id: normal},
	}
	h := newHarness(t, f, defaultCfg, nil)
	r := decode(t, h.post(body(t, map[string]any{"url": n.URL}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Len(t, r.Exact, 1)
	require.Equal(t, normal.Id, r.Exact[0].Id)

	f.bound[n.URLHash] = []string{folded.Id}
	cand := summaryOf("相似说法", false)
	f.similar = []Candidate{{Claim: cand, Similarity: 0.6, Basis: BasisTitle}}
	r = decode(t, h.post(body(t, map[string]any{"url": n.URL, "title": "相似说法"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType, "all folded → miss → similar step")
	require.Empty(t, r.Exact)
	require.Equal(t, cand.Id, r.Candidates[0].Claim.Id)
	require.Equal(t, oapi.Title, r.Candidates[0].Basis)
}

// TestFR_PL_1_Related: a miss with a title and snippet returns the candidates with rank 1..n, at most
// lookup.max_candidates, and sends the title and snippet as chunks.
func TestFR_PL_1_Related(t *testing.T) {
	f := &fakeClaims{}
	for i := range 7 {
		f.similar = append(f.similar, Candidate{Claim: summaryOf("候选", false), Similarity: 0.9 - float64(i)*0.05, Basis: BasisSnippet})
	}
	h := newHarness(t, f, Config{Threshold: 0.3, MaxCandidates: 4}, nil)
	r := decode(t, h.post(body(t, map[string]any{
		"url": "https://news.example.com/x", "title": "接种疫苗会导致自闭症？ - 新浪新闻", "snippet": "据报道，接种疫苗会导致自闭症的说法在网上流传。",
	}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Len(t, r.Candidates, 4)
	for i, c := range r.Candidates {
		require.Equal(t, i+1, c.Rank)
		require.Equal(t, oapi.Snippet, c.Basis, "basis is passed through (CI-B-008 (1))")
	}
	require.True(t, r.CanCreate)
	require.Contains(t, f.lastQ.TitleChunks, "接种疫苗会导致自闭症？")
	require.Contains(t, f.lastQ.SnippetChunks, "据报道，接种疫苗会导致自闭症的说法在网上流传")
	require.Equal(t, 0.3, f.lastQ.Threshold)
	require.Equal(t, 4, f.lastQ.Limit)
}

// TestFR_PL_1_E29_BelowThresholdIsNone: no candidate (or only scores under the threshold, which the reader should
// never return) → none with the create entry.
func TestFR_PL_1_E29_BelowThresholdIsNone(t *testing.T) {
	f := &fakeClaims{}
	h := newHarness(t, f, defaultCfg, nil)
	r := decode(t, h.post(body(t, map[string]any{"title": "毫不相干的页面标题"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
	require.Empty(t, r.Candidates)
	require.True(t, r.CanCreate)

	f.similar = []Candidate{{Claim: summaryOf("低分", false), Similarity: 0.29, Basis: BasisTitle}}
	r = decode(t, h.post(body(t, map[string]any{"title": "毫不相干的页面标题"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType, "a score under the threshold is never shown")
	require.Empty(t, r.Candidates)
}

// TestFR_PL_1_E24_NoURL: without url (full-URL lookup off, E12, or a URL over 2048 characters, E24) the request
// is a miss that goes to the similar step with domain_hash, title and snippet; url_hash is null. A URL whose
// normalised form grows past 2048 characters is treated the same way.
func TestFR_PL_1_E24_NoURL(t *testing.T) {
	f := &fakeClaims{similar: []Candidate{{Claim: summaryOf("候选", false), Similarity: 0.5, Basis: BasisTitle}}}
	h := newHarness(t, f, defaultCfg, nil)
	r := decode(t, h.post(body(t, map[string]any{"title": "候选说法", "snippet": "一段正文。"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Nil(t, r.UrlHash)
	require.Zero(t, f.boundN, "no url → no exact step")

	grows := "https://example.com/" + strings.Repeat("中", 700) // 720 characters, about 6 300 once percent-encoded
	r = decode(t, h.post(body(t, map[string]any{"url": grows, "title": "候选说法"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Nil(t, r.UrlHash)
	require.Zero(t, f.boundN)

	w := h.post(body(t, map[string]any{"url": "https://example.com/" + strings.Repeat("a", MaxURLLength)}), "")
	require.Equal(t, http.StatusBadRequest, w.Code, "a client must not send a URL over 2048 characters")
}

// TestFR_PL_1_E25_NoTitleNoSnippet: a page without title and text is matched by URL only; a miss is none and the
// similar step is never run.
func TestFR_PL_1_E25_NoTitleNoSnippet(t *testing.T) {
	f := &fakeClaims{similar: []Candidate{{Claim: summaryOf("不该出现", false), Similarity: 0.9}}}
	h := newHarness(t, f, defaultCfg, nil)
	for _, b := range []map[string]any{
		{"url": "https://example.com/empty"},
		{"url": "https://example.com/empty", "title": "  ", "snippet": "\n\t "},
		{},
	} {
		r := decode(t, h.post(body(t, b), ""))
		require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
		require.True(t, r.CanCreate)
	}
	require.Zero(t, f.similarN)
}

// TestFR_PL_1_E56_Unverifiable: a page on a domain of lookup.unverifiable_domains answers unverifiable with
// can_create false and no claims, whether the URL or only domain_hash is sent; the database is not asked. The list
// is normalised like a page host (case, www., IDN); subdomains are not covered.
func TestFR_PL_1_E56_Unverifiable(t *testing.T) {
	f := &fakeClaims{similar: []Candidate{{Claim: summaryOf("不该出现", false), Similarity: 0.9}}}
	cfg := defaultCfg
	cfg.Unverifiable = DomainHashes([]string{"WWW.Shop.Example.com", "购物.cn", "not a host/"})
	h := newHarness(t, f, cfg, nil)
	shop := mustNorm(t, "https://shop.example.com/")
	for _, b := range []map[string]any{
		{"url": "https://www.shop.example.com/item/1?spm=a", "title": "爆款商品"},
		{"domain_hash": shop.DomainHash, "title": "爆款商品"},
		{"url": "https://购物.cn/p", "title": "爆款商品"},
	} {
		r := decode(t, h.post(body(t, b), ""))
		require.Equal(t, oapi.LookupResponseResultTypeUnverifiable, r.ResultType)
		require.False(t, r.CanCreate)
		require.Empty(t, r.Exact)
		require.Empty(t, r.Candidates)
	}
	require.Zero(t, f.boundN)
	require.Zero(t, f.similarN)

	r := decode(t, h.post(body(t, map[string]any{"url": "https://m.shop.example.com/item/1", "title": "爆款商品"}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType, "a subdomain is not on the list")
	require.Len(t, DomainHashes([]string{"WWW.Shop.Example.com", "购物.cn", "not a host/"}), 2)
}

// TestFR_PL_1_E13_DatabaseFails503: a database error or a database that does not answer within the lookup timeout
// is 503 SERVICE_UNAVAILABLE at once, so the side panel shows 暂时无法查询 and the page is not affected.
func TestFR_PL_1_E13_DatabaseFails503(t *testing.T) {
	for name, f := range map[string]*fakeClaims{
		"error": {err: errors.New("connection refused")},
		"hang":  {block: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, f, defaultCfg, nil)
			start := time.Now()
			w := h.post(body(t, map[string]any{"url": "https://example.com/a", "title": "标题"}), "")
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			require.Less(t, time.Since(start), 2*time.Second)
			var e oapi.Error
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e))
			require.Equal(t, oapi.SERVICEUNAVAILABLE, e.Code)
		})
	}
	// config_params unreadable: also 503
	logs := &bytes.Buffer{}
	log := logging.NewTo(logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Gates: authtest.Gates(&authtest.Accounts{}), Log: log, Claims: &fakeClaims{},
		Config: failingConfig{}, Timeout: time.Second,
	})})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup", strings.NewReader(`{"domain_hash":"0123456789abcdef"}`))
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

type failingConfig struct{}

func (failingConfig) Load(context.Context) (Config, error) {
	return Config{}, errors.New("params down")
}

// TestFR_PL_1_RedisDownFallsBackToPostgreSQL: with a Redis that refuses every call the lookup still answers from
// PostgreSQL (Redis is an accelerator, never a dependency of the answer).
func TestFR_PL_1_RedisDownFallsBackToPostgreSQL(t *testing.T) {
	n := mustNorm(t, "https://news.example.com/redis-down")
	c := summaryOf("说法", false)
	f := &fakeClaims{bound: map[string][]string{n.URLHash: {c.Id}}, claims: map[string]oapi.ClaimSummary{c.Id: c}}
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = dead.Close() })
	h := newHarness(t, f, defaultCfg, dead)
	r := decode(t, h.post(body(t, map[string]any{"url": n.URL}), ""))
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Contains(t, h.logs.String(), "lookup cache unavailable")
}

// TestFR_PL_1_GuestAndToken: guests may look up (FR-AC-8); a valid token changes nothing; a token that is sent but
// invalid is 401 UNAUTHENTICATED (auth.Optional, CI-044).
func TestFR_PL_1_GuestAndToken(t *testing.T) {
	h := newHarness(t, &fakeClaims{}, defaultCfg, nil)
	b := body(t, map[string]any{"title": "标题"})
	require.Equal(t, http.StatusOK, h.post(b, "").Code)
	require.Equal(t, http.StatusOK, h.post(b, "Bearer "+ids.NewULID()).Code)
	w := h.post(b, "Bearer not-a-token")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Body.String(), string(oapi.UNAUTHENTICATED))
}

// TestFR_PL_1_Validation: LookupRequest is checked field by field (400 VALIDATION_FAILED with the field name).
func TestFR_PL_1_Validation(t *testing.T) {
	h := newHarness(t, &fakeClaims{}, defaultCfg, nil)
	for name, tc := range map[string]struct{ body, field string }{
		"not json":            {`not json`, "body"},
		"array":               {`[]`, "body"},
		"no domain_hash":      {`{"title":"标题"}`, "domain_hash"},
		"upper-case hash":     {`{"domain_hash":"0123456789ABCDEF"}`, "domain_hash"},
		"short hash":          {`{"domain_hash":"0123"}`, "domain_hash"},
		"ftp url":             {`{"domain_hash":"0123456789abcdef","url":"ftp://example.com/a"}`, "url"},
		"not a url":           {`{"domain_hash":"0123456789abcdef","url":"example"}`, "url"},
		"title over 200":      {`{"domain_hash":"0123456789abcdef","title":"` + strings.Repeat("标", MaxTitle+1) + `"}`, "title"},
		"snippet over 500":    {`{"domain_hash":"0123456789abcdef","snippet":"` + strings.Repeat("文", MaxSnippet+1) + `"}`, "snippet"},
		"title not a string":  {`{"domain_hash":"0123456789abcdef","title":5}`, "body"},
		"empty body":          {``, "body"},
		"body over the limit": {`{"domain_hash":"0123456789abcdef","snippet":"` + strings.Repeat("x", maxBody) + `"}`, "body"},
	} {
		t.Run(name, func(t *testing.T) {
			w := h.post(tc.body, "")
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), `"field":"`+tc.field+`"`)
		})
	}
	ok := `{"domain_hash":"0123456789abcdef","title":"` + strings.Repeat("标", MaxTitle) + `","snippet":"` + strings.Repeat("文", MaxSnippet) + `"}`
	require.Equal(t, http.StatusOK, h.post(ok, "").Code, "the limits themselves are allowed")
	require.Equal(t, http.StatusOK, h.post(" \n\t"+ok, "").Code, "white space before the object is valid JSON")
}

// TestFR_PL_1_SnippetNeverLogged: the snippet and title appear in no log line and no error body, also when the
// database and Redis fail (spec 13.1: 服务端不写库、不写日志).
func TestFR_PL_1_SnippetNeverLogged(t *testing.T) {
	const secret = "隐私片段MARKER-7f3a"
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = dead.Close() })
	h := newHarness(t, &fakeClaims{err: errors.New("db down")}, defaultCfg, dead)
	for _, b := range []string{
		body(t, map[string]any{"url": "https://example.com/p", "title": secret, "snippet": secret + "。"}),
		body(t, map[string]any{"url": "https://example.com/p", "snippet": secret + strings.Repeat("长", MaxSnippet)}),
	} {
		w := h.post(b, "")
		require.NotContains(t, w.Body.String(), secret)
	}
	require.NotEmpty(t, h.logs.String())
	require.NotContains(t, h.logs.String(), secret)
	require.NotContains(t, h.logs.String(), "example.com/p")
}

// TestFR_PL_1_Chunks: titles split at site separators; snippets into sentences, long ones at commas, very long
// clauses into overlapping windows; chunks are distinct, capped, and too-short pieces are dropped.
func TestFR_PL_1_Chunks(t *testing.T) {
	tc, sc := Chunks("  接种疫苗会导致自闭症？ - 新浪新闻_健康频道 ", "据报道。接种疫苗会导致自闭症？\n另有消息称，某市将于下周起全面停止供水，官方尚未回应，网友纷纷转发并且争论不休，评论区里有人贴出了所谓的内部文件截图。")
	require.Equal(t, []string{"接种疫苗会导致自闭症？ - 新浪新闻_健康频道", "接种疫苗会导致自闭症？", "新浪新闻", "健康频道"}, tc)
	require.Equal(t, "接种疫苗会导致自闭症", sc[0], "'据报道' is shorter than 4 characters")
	require.Contains(t, sc, "某市将于下周起全面停止供水")

	tc, sc = Chunks("", "")
	require.Empty(t, tc)
	require.Empty(t, sc)

	lr := make([]rune, 130)
	for i := range lr {
		lr[i] = rune(0x4E00 + i) // distinct characters, so no two windows are equal
	}
	long := string(lr)
	_, sc = Chunks("", long)
	require.Len(t, sc, 6) // windows at 0, 20, ..., 100 (the last reaches the end)
	for _, c := range sc {
		require.LessOrEqual(t, len([]rune(c)), window)
	}

	var many []string
	for i := range 30 {
		many = append(many, strings.Repeat(string(rune('甲'+i)), 5))
	}
	_, sc = Chunks("", strings.Join(many, "。"))
	require.Len(t, sc, maxSnippetChunks)

	tc, sc = Chunks("同一句话", "同一句话。")
	require.Equal(t, []string{"同一句话"}, tc)
	require.Empty(t, sc, "a snippet chunk equal to a title chunk is dropped")
}

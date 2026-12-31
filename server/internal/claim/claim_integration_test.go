//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clk   *clock.Fake
	e     *gin.Engine
	accts *authtest.Accounts
	mats  *fakeMaterials // the object store of FR-CL-5 tests (MinIO comes with presignUpload, CI-B-006)
	pages PageCache      // the claim-page cache of the module; tests that write rows directly drop it, as writers do
}

// newHarness mounts the claim module on a pool of maxConns connections (0 = testenv default) with the production
// account.Directory. search, when set, is the primary searcher (E36 tests).
func newHarness(t *testing.T, maxConns int32, search Searcher) *harness {
	t.Helper()
	return newHarnessStore(t, maxConns, search, nil)
}

// newHarnessStore is newHarness with store as the object store (MaterialVerifier and Uploader); nil = the fake store,
// with no Uploader (presignUpload 503).
func newHarnessStore(t *testing.T, maxConns int32, search Searcher, store *MinIOMaterials) *harness {
	t.Helper()
	return newHarnessWith(t, maxConns, search, store, nil)
}

// newHarnessWith is newHarnessStore; mod, when set, changes the service before it is mounted (its pool is s.Pool).
func newHarnessWith(t *testing.T, maxConns int32, search Searcher, store *MinIOMaterials, mod func(s *Service)) *harness {
	t.Helper()
	pool := testenv.PG(t) // skips without YT_TEST_PG_DSN, migrates up once
	if maxConns > 0 {
		cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
	}
	rdb, n := testenv.Redis(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	log := logging.NewTo(io.Discard, "api-server", "error")
	accts := &authtest.Accounts{}
	mats := &fakeMaterials{objects: map[string]fakeObject{}}
	d := Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(accts), Log: log, Users: account.Directory{},
		Votes: votesAdapter{}, Search: search, Materials: mats,
	}
	if store != nil {
		d.Materials, d.Uploads = store, store
	}
	svc := NewService(d)
	if mod != nil {
		mod(svc)
	}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{module(d, svc)})
	return &harness{t: t, pool: pool, clk: clk, e: e, accts: accts, mats: mats, pages: PageCache{Redis: rdb, NS: n}}
}

// votesAdapter is the production adapter of cmd/api (claimVotes): vote.Reader on the caller's transaction.
type votesAdapter struct{}

func (votesAdapter) Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error) {
	return vote.Reader{}.Stats(ctx, tx, claimID)
}

func (votesAdapter) Mine(ctx context.Context, q claimdb.DBTX, claimID, userID string) (oapi.MyVotes, error) {
	return vote.Reader{}.Mine(ctx, q, claimID, userID)
}

func (votesAdapter) RecentVoters(ctx context.Context, tx pgx.Tx, claimIDs []string, since time.Time) (map[string][]string, error) {
	return vote.Reader{}.RecentVoters(ctx, tx, claimIDs, since)
}

// wantVotes is the expected my_votes: dislike is always sent (CI-O-002), false unless the case sets it.
func wantVotes(m oapi.MyVotes) *oapi.MyVotes {
	if m.Dislike == nil {
		f := false
		m.Dislike = &f
	}
	return &m
}

// wantStats is the expected stats: dislike_count is always sent (CI-O-002), 0 unless the case sets it.
func wantStats(s oapi.ClaimStats) *oapi.ClaimStats {
	if s.DislikeCount == nil {
		z := 0
		s.DislikeCount = &z
	}
	if s.PartlyCredibleCount == nil { // always sent too (CI-O-003)
		z := 0
		s.PartlyCredibleCount = &z
	}
	return &s
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

// create posts createClaim as user with key ("" = a new key).
func (h *harness) create(user, key string, body any) *httptest.ResponseRecorder {
	raw, err := json.Marshal(body)
	require.NoError(h.t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if key == "" {
		key = "k-" + ids.NewULID()
	}
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *harness) search(v url.Values) (*httptest.ResponseRecorder, oapi.ClaimPage) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/claims?"+v.Encode(), nil) // no token: guests may search
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	var p oapi.ClaimPage
	if w.Code == http.StatusOK {
		require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	}
	return w, p
}

func (h *harness) count(sql string, args ...any) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

var (
	contractOnce sync.Once
	contractDoc  *openapi3.T
	contractErr  error
)

// schemaCheck validates body against components.schemas[name] of api/openapi.yaml.
func schemaCheck(t *testing.T, name string, body []byte) {
	t.Helper()
	contractOnce.Do(func() {
		contractDoc, contractErr = openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	})
	require.NoError(t, contractErr)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, contractDoc.Components.Schemas[name].Value.VisitJSON(v), "%s: %s", name, body)
}

// marker returns a token no other test data contains, so searches in the shared test database see only this test's
// claims.
func marker() string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 10)
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))]
	}
	return "zq" + string(b)
}

// rareHan returns two random CJK characters (a two-character keyword shares no trigram with a title containing it).
func rareHan() string {
	return string([]rune{rune(0x4E00 + rand.IntN(0x9FA5-0x4E00)), rune(0x4E00 + rand.IntN(0x9FA5-0x4E00))})
}

type outboxRow struct {
	Type    string
	Payload map[string]any
}

func (h *harness) outbox(claimID string) []outboxRow {
	rows, err := h.pool.Query(context.Background(),
		`SELECT event_type, payload FROM outbox_events WHERE aggregate_id = $1 ORDER BY created_at, event_type`, claimID)
	require.NoError(h.t, err)
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var typ string
		var env map[string]any
		require.NoError(h.t, rows.Scan(&typ, &env))
		p, _ := env["payload"].(map[string]any)
		out = append(out, outboxRow{Type: typ, Payload: p})
	}
	require.NoError(h.t, rows.Err())
	return out
}

func TestFR_CL_2_CreateClaim_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()

	w := h.create(u, "", map[string]any{"title": "  网传某地自来水含致癌物  ", "domain": "livelihood"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "ClaimDetail", w.Body.Bytes())
	var d oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
	require.Equal(t, "网传某地自来水含致癌物", d.Claim.Title)
	require.Equal(t, oapi.Domain("livelihood"), d.Claim.Domain)
	require.Equal(t, oapi.ClaimSummaryStatusNormal, d.Claim.Status)
	require.Equal(t, oapi.ClaimSummaryVerdictState("no_verdict"), d.Claim.VerdictState)
	require.Nil(t, d.Claim.Verdict)
	require.Equal(t, u, d.Creator.Id)
	require.NotEmpty(t, d.Creator.Nickname)
	require.Equal(t, wantStats(oapi.ClaimStats{}), d.Stats, "the creator sees their own claim's stats, all zero (CI-B-004 (7))")
	require.Equal(t, wantVotes(oapi.MyVotes{Like: false, Credibility: nil}), d.MyVotes)
	require.Equal(t, 0, *d.SourcesCount)
	require.Equal(t, h.clk.Now(), d.Claim.CreatedAt)

	require.Equal(t, 1, h.count(`SELECT count(*) FROM claims WHERE id = $1 AND creator_id = $2 AND title = $3`, d.Claim.Id, u, d.Claim.Title))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM claim_sources WHERE claim_id = $1`, d.Claim.Id))
	ev := h.outbox(d.Claim.Id)
	require.Len(t, ev, 1)
	require.Equal(t, "claim.created", ev[0].Type)
	require.Equal(t, map[string]any{"claim_id": d.Claim.Id, "creator_id": u, "domain": "livelihood", "source": "web"}, ev[0].Payload)
}

func TestFR_CL_2_CreateClaimWithSource_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	raw := "https://WWW.Example.com/news/" + marker() + "/?utm_source=wx&id=7#c"
	n, err := lookup.NormalizeURL(raw, nil)
	require.NoError(t, err)

	w := h.create(u, "", map[string]any{"title": "某品牌奶粉被检出问题", "domain": "health", "source_url": raw, "via": "plugin"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "ClaimDetail", w.Body.Bytes())
	var d oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
	require.Equal(t, 1, *d.SourcesCount)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM claim_sources WHERE claim_id = $1 AND url_hash = $2 AND url = $3 AND bound_by = $4`,
		d.Claim.Id, n.URLHash, n.URL, u), "stored normalised, bound_by = creator")

	ev := h.outbox(d.Claim.Id)
	require.Len(t, ev, 2)
	types := map[string]map[string]any{ev[0].Type: ev[0].Payload, ev[1].Type: ev[1].Payload}
	require.Equal(t, "plugin", types["claim.created"]["source"])
	require.Equal(t, map[string]any{"claim_id": d.Claim.Id, "url_hash": n.URLHash, "bound_by": u}, types["claim.source_bound"])
}

func TestFR_CL_2_CreateClaimInvalid_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	before := h.count(`SELECT count(*) FROM claims WHERE creator_id = $1`, u)
	for name, body := range map[string]any{
		"short title": map[string]any{"title": "太短", "domain": "health"},
		"bad domain":  map[string]any{"title": "一二三四五六", "domain": "sports"},
		"bad url":     map[string]any{"title": "一二三四五六", "domain": "health", "source_url": "javascript:alert(1)"},
	} {
		w := h.create(u, "", body)
		require.Equal(t, http.StatusBadRequest, w.Code, name)
		schemaCheck(t, "Error", w.Body.Bytes())
		require.Contains(t, w.Body.String(), "VALIDATION_FAILED", name)
	}
	require.Equal(t, before, h.count(`SELECT count(*) FROM claims WHERE creator_id = $1`, u), "nothing created")

	// a body over 16 KiB is refused as too large, not as invalid JSON
	w := h.create(u, "", map[string]any{"title": "一二三四五六", "domain": "health", "pad": string(bytes.Repeat([]byte("x"), maxBody))})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), `"max_bytes"`)

	// no Idempotency-Key → 400, nothing created
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims", bytes.NewReader([]byte(`{"title":"一二三四五六","domain":"health"}`)))
	req.Header.Set("Authorization", "Bearer "+u)
	w = httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "IDEMPOTENCY_KEY_REQUIRED")
	require.Equal(t, before, h.count(`SELECT count(*) FROM claims WHERE creator_id = $1`, u))
}

// Replay returns the stored 201; racing identical requests create one claim; the same key with another body is 422.
func TestFR_CL_2_CreateClaimIdempotent_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	key := "k-" + ids.NewULID()
	body := map[string]any{"title": "重复提交的说法" + marker(), "domain": "technology", "source_url": "https://example.com/" + marker()}

	var wg sync.WaitGroup
	codes := make([]int, 12)
	bodies := make([]string, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.create(u, key, body)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait()
	var first string
	for i, c := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusConflict}, c, bodies[i]) // 409 REQUEST_IN_PROGRESS while the first runs
		if c == http.StatusCreated {
			if first == "" {
				first = bodies[i]
			}
			require.JSONEq(t, first, bodies[i], "every 201 is the same response")
		}
	}
	require.NotEmpty(t, first)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM claims WHERE creator_id = $1`, u), "exactly one claim")

	w := h.create(u, key, body)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.JSONEq(t, first, w.Body.String())

	w = h.create(u, key, map[string]any{"title": "另一个不同的说法标题", "domain": "technology"})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Contains(t, w.Body.String(), "IDEMPOTENCY_KEY_REUSED")
	require.Equal(t, 1, h.count(`SELECT count(*) FROM claims WHERE creator_id = $1`, u))
	require.Equal(t, 1, h.count(`SELECT count(*) FROM claim_sources WHERE bound_by = $1`, u))
}

// AGENTS.md §8: with a pool of 2, 12 concurrent creates (params read before the transaction, nickname read on the
// transaction) all finish; a second connection taken inside the transaction would deadlock here.
func TestFR_CL_2_CreateClaimPoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	users := make([]string, 12)
	for i := range users {
		users[i] = h.user()
	}
	done := make(chan int, len(users))
	for i, u := range users {
		go func(i int, u string) {
			w := h.create(u, "", map[string]any{"title": fmt.Sprintf("连接池测试说法 %d %s", i, marker()), "domain": "other", "source_url": "https://example.com/p/" + marker()})
			done <- w.Code
		}(i, u)
	}
	timeout := time.After(20 * time.Second)
	for range users {
		select {
		case c := <-done:
			require.Equal(t, http.StatusCreated, c)
		case <-timeout:
			t.Fatal("createClaim deadlocked on a pool of 2 connections")
		}
	}
}

// TestFR_CL_2_E30_SimilarTitle: before submitting, the client searches the title and shows similar claims; the user
// may still create the claim (E30 does not refuse).
func TestFR_CL_2_E30_SimilarTitle_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	// a random stem, so claims left by earlier runs in the shared test database are not similar
	stem := rareHan() + rareHan() + rareHan() + rareHan()
	existing := "网传" + stem + "是真的吗"
	w := h.create(u, "", map[string]any{"title": existing, "domain": "technology"})
	require.Equal(t, http.StatusCreated, w.Code)
	var first oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))

	draft := "网传" + stem + "真的吗" // not a substring of the existing title, but trigram-similar
	require.NotContains(t, existing, draft)
	_, p := h.search(url.Values{"q": {draft}})
	require.NotEmpty(t, p.Items, "the similar claim is offered")
	require.Equal(t, first.Claim.Id, p.Items[0].Id)

	w = h.create(u, "", map[string]any{"title": draft, "domain": "technology"})
	require.Equal(t, http.StatusCreated, w.Code, "the user may go on and create it")
	_, p = h.search(url.Values{"q": {draft}})
	require.Len(t, p.Items, 2)
	require.Equal(t, draft, p.Items[0].Title, "the exact title ranks first")
}

func TestFR_CL_2_SearchKeyword_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	m, han := marker(), rareHan()
	mk := func(title, domain string, hot float64, folded bool) string {
		w := h.create(u, "", map[string]any{"title": title, "domain": domain})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		status := "normal"
		if folded {
			status = "folded"
		}
		_, err := h.pool.Exec(context.Background(), `UPDATE claims SET hot_score = $2, status = $3 WHERE id = $1`, d.Claim.Id, hot, status)
		require.NoError(t, err)
		return d.Claim.Id
	}
	cold := mk("关于"+han+"的传言是真的吗 "+m, "health", 1, false)
	hot := mk("网上流传的"+han+"说法 "+m, "health", 50, false)
	other := mk("另一个领域的"+han+"传闻 "+m, "finance", 99, false)
	folded := mk("已经被折叠的"+han+"说法 "+m, "health", 500, true)
	pctKey, plainKey := rareHan(), rareHan()
	percent := mk("据说达到100%"+pctKey+"的人都信了", "other", 0, false)
	mk("据说这是一个"+plainKey+"的说法", "other", 0, false) // "%"+plainKey or "_"+plainKey match only if unescaped

	// a two-character keyword has no trigram in common with the titles; the substring match finds them
	w, p := h.search(url.Values{"q": {" " + han + " "}})
	require.Equal(t, http.StatusOK, w.Code)
	schemaCheck(t, "ClaimPage", w.Body.Bytes())
	got := []string{}
	for _, it := range p.Items {
		got = append(got, it.Id)
	}
	require.Equal(t, []string{other, hot, cold}, got, "equal relevance → by hot_score; folded claims never appear")
	require.NotContains(t, got, folded)
	require.EqualValues(t, 3, *p.Total)
	require.False(t, p.HasMore)

	_, p = h.search(url.Values{"q": {han}, "domain": {"health"}})
	require.Len(t, p.Items, 2, "domain filter")

	_, p = h.search(url.Values{"q": {han}, "page_size": {"2"}})
	require.Len(t, p.Items, 2)
	require.True(t, p.HasMore)
	require.EqualValues(t, 3, *p.Total)
	_, p = h.search(url.Values{"q": {han}, "page_size": {"2"}, "page": {"2"}})
	require.Len(t, p.Items, 1)
	require.Equal(t, cold, p.Items[0].Id)
	require.False(t, p.HasMore)

	// LIKE metacharacters are literal. The keys are rare two-character strings inside a run of Chinese text, so no
	// trigram similarity can match them; only the substring test can, and only when % and _ are escaped.
	_, p = h.search(url.Values{"q": {"0%" + pctKey}})
	require.Len(t, p.Items, 1)
	require.Equal(t, percent, p.Items[0].Id)
	_, p = h.search(url.Values{"q": {"%" + plainKey}})
	require.Empty(t, p.Items, `"%" is not a wildcard`)
	_, p = h.search(url.Values{"q": {"_" + plainKey}})
	require.Empty(t, p.Items, `"_" is not a wildcard`)

	// no match at all: an empty page, not an error
	w, p = h.search(url.Values{"q": {marker() + marker()}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, p.Items)
	require.EqualValues(t, 0, *p.Total)
	require.JSONEq(t, `[]`, string(mustJSON(t, p.Items)))

	w, _ = h.search(url.Values{"page_size": {"51"}})
	require.Equal(t, http.StatusBadRequest, w.Code)
	schemaCheck(t, "Error", w.Body.Bytes())
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// An empty keyword lists the newest claims (folded ones excluded).
func TestFR_CL_2_SearchLatest_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	// Rows dated in the future would sort first in every later "newest" or hot-list test of this namespace: fold
	// them when the test ends (and any an interrupted earlier run left behind).
	foldFuture := func() {
		_, err := h.pool.Exec(context.Background(), `UPDATE claims SET status = 'folded' WHERE created_at >= '2199-01-01' AND status = 'normal'`)
		require.NoError(t, err)
	}
	foldFuture()
	t.Cleanup(foldFuture)
	// far in the future and later than any earlier run of this test (the shared test database keeps their rows)
	h.clk.Set(time.Date(2199, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Since(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))).Truncate(time.Microsecond))
	var made []string
	for i := 0; i < 3; i++ {
		h.clk.Advance(time.Second)
		w := h.create(u, "", map[string]any{"title": fmt.Sprintf("最新说法第 %d 条 %s", i, marker()), "domain": "education"})
		require.Equal(t, http.StatusCreated, w.Code)
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		made = append(made, d.Claim.Id)
	}
	_, p := h.search(url.Values{"page_size": {"50"}, "domain": {"education"}})
	mine := map[string]bool{made[0]: true, made[1]: true, made[2]: true}
	var order []string
	for i, it := range p.Items {
		if i > 0 {
			prev := p.Items[i-1]
			require.False(t, it.CreatedAt.After(prev.CreatedAt), "newest first")
		}
		if mine[it.Id] {
			order = append(order, it.Id)
		}
	}
	require.Equal(t, []string{made[2], made[1], made[0]}, order, "this run's claims, newest first")
}

// TestFR_CL_2_SearchOptionalToken_Integration (CI-A-014 (1)): searchClaims is mounted with g.Optional(), like the
// other guest-callable reads. No token → guest search; a valid token (also a banned account's: reads do not check
// bans) → the same page; a token that is sent but bad → 401 UNAUTHENTICATED, never a silent guest view (CI-044).
func TestFR_CL_2_SearchOptionalToken_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	m := marker()
	w := h.create(u, "", map[string]any{"title": "关于令牌检查的说法 " + m, "domain": "other"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.ClaimDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
	path := "/api/v1/claims?" + url.Values{"q": {m}}.Encode()

	pageIDs := func(w *httptest.ResponseRecorder) []string {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		schemaCheck(t, "ClaimPage", w.Body.Bytes())
		var p oapi.ClaimPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		out := []string{}
		for _, it := range p.Items {
			out = append(out, it.Id)
		}
		return out
	}
	guest := pageIDs(h.get("", path))
	require.Equal(t, []string{d.Claim.Id}, guest)
	require.Equal(t, guest, pageIDs(h.get(u, path)), "a logged-in caller sees the guest result")
	banned := h.user()
	h.accts.Ban(banned)
	require.Equal(t, guest, pageIDs(h.get(banned, path)), "reads do not check bans")

	w = h.get("not-a-token", path)
	require.Equal(t, http.StatusUnauthorized, w.Code, "a token that is sent is never ignored (CI-044)")
	schemaCheck(t, "Error", w.Body.Bytes())
	require.Equal(t, "UNAUTHENTICATED", errorOf(t, w).Code)
}

type failingSearcher struct{}

func (failingSearcher) Search(context.Context, SearchQuery) (SearchResult, error) {
	return SearchResult{}, fmt.Errorf("elasticsearch: connection refused")
}

// TestFR_CL_2_E36_SearchFallsBackToPostgres: the primary searcher (Elasticsearch, P1) fails → pg_trgm answers,
// sorted by similarity, 200.
func TestFR_CL_2_E36_SearchFallsBackToPostgres_Integration(t *testing.T) {
	h := newHarness(t, 0, failingSearcher{})
	u := h.user()
	m := marker()
	w := h.create(u, "", map[string]any{"title": "降级检索测试说法 " + m, "domain": "other"})
	require.Equal(t, http.StatusCreated, w.Code)
	w, p := h.search(url.Values{"q": {m}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, p.Items, 1)
	require.Contains(t, p.Items[0].Title, m)
}

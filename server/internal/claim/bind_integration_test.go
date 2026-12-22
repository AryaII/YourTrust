//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// bind posts bindClaimSource as token ("" = guest).
func (h *harness) bind(token, claimID string, body any) *httptest.ResponseRecorder {
	raw, err := json.Marshal(body)
	require.NoError(h.t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/"+claimID+"/sources", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func bindBody(url string) map[string]any { return map[string]any{"url": url, "via": "manual"} }

// sources counts the claim_sources rows of claimID.
func (h *harness) sources(claimID string) int {
	return h.count(`SELECT count(*) FROM claim_sources WHERE claim_id = $1`, claimID)
}

// boundEvents returns the claim.source_bound outbox rows of claimID.
func (h *harness) boundEvents(claimID string) []outboxRow {
	var out []outboxRow
	for _, r := range h.outbox(claimID) {
		if r.Type == "claim.source_bound" {
			out = append(out, r)
		}
	}
	return out
}

func pageURL() string { return "https://news.example.com/bind/" + ids.NewULID() }

// needRedis skips a test whose limit numbers assume the shared Redis window (without Redis each instance allows half).
func needRedis(t *testing.T) {
	t.Helper()
	if rdb, _ := testenv.Redis(t); rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
}

// TestFR_PL_5_Bind_Integration: a confirm stores one claim_sources row (bound_by = the caller, the normalised URL)
// and one claim.source_bound outbox row in the same transaction; the answer matches BindSourceResponse.
func TestFR_PL_5_Bind_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	page := pageURL()
	w := h.bind(u, c, map[string]any{"url": page + "/?utm_source=wx#c", "via": "ai", "candidate_rank": 2})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "BindSourceResponse", w.Body.Bytes())
	n, err := lookup.NormalizeURL(page, nil)
	require.NoError(t, err)
	var got oapi.BindSourceResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Equal(t, oapi.BindSourceResponse{ClaimId: c, UrlHash: n.URLHash, Bound: true}, got)

	var url, by string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT url, bound_by FROM claim_sources WHERE claim_id = $1 AND url_hash = $2`, c, n.URLHash).Scan(&url, &by))
	require.Equal(t, n.URL, url)
	require.Equal(t, u, by)
	ev := h.boundEvents(c)
	require.Len(t, ev, 1)
	require.Equal(t, map[string]any{"claim_id": c, "url_hash": n.URLHash, "bound_by": u}, ev[0].Payload)
}

// TestFR_PL_5_E27_RepeatChangesNothing_Integration: the same user confirming again (the page written another way),
// and then a second user confirming the same pair, all get the same 200; one row, one event, bound_by the first.
func TestFR_PL_5_E27_RepeatChangesNothing_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u, other := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	page := pageURL()
	first := h.bind(u, c, bindBody(page))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	for _, w := range []*httptest.ResponseRecorder{
		h.bind(u, c, bindBody(page)),
		h.bind(u, c, bindBody(page+"/#again")),
		h.bind(other, c, bindBody(page)),
	} {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.JSONEq(t, first.Body.String(), w.Body.String())
	}
	require.Equal(t, 1, h.sources(c))
	require.Len(t, h.boundEvents(c), 1)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM claim_sources WHERE claim_id = $1 AND bound_by = $2`, c, u))

	// One page may be bound to several claims (spec 13.1); one claim to several pages.
	c2 := testenv.NewClaim(t, h.pool, h.user(), false).ID
	require.Equal(t, http.StatusOK, h.bind(u, c2, bindBody(page)).Code)
	require.Equal(t, http.StatusOK, h.bind(u, c, bindBody(pageURL())).Code)
	require.Equal(t, 2, h.sources(c))
	require.Equal(t, 1, h.sources(c2))
}

// TestFR_PL_5_E27_ConcurrentConfirms_Integration: 20 parallel confirms of one (url, claim) pair by two users all
// answer 200 with the same body; exactly one row and one claim.source_bound event exist afterwards.
func TestFR_PL_5_E27_ConcurrentConfirms_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	users := []string{h.user(), h.user()}
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	page := pageURL()
	var wg sync.WaitGroup
	bodies := make(chan string, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := h.bind(users[i%2], c, bindBody(page))
			if w.Code != http.StatusOK {
				t.Errorf("status %d: %s", w.Code, w.Body.String())
			}
			bodies <- w.Body.String()
		}()
	}
	wg.Wait()
	close(bodies)
	var first string
	for b := range bodies {
		if first == "" {
			first = b
		}
		require.JSONEq(t, first, b)
	}
	require.Equal(t, 1, h.sources(c))
	require.Len(t, h.boundEvents(c), 1)
}

// TestFR_PL_5_E28_TwentyFirstBindRefused_Integration: with lookup.bind_per_hour = 20 (seed), a user's 21st confirm
// within an hour is 429 BIND_RATE_LIMITED with Retry-After and binds nothing. Repeats of an existing binding use no
// quota and still answer 200 at the limit (E27 wins: "repeated confirms all return 200"). Another user is not
// affected; an hour later (fake clock) the user may bind again.
func TestFR_PL_5_E28_TwentyFirstBindRefused_Integration(t *testing.T) {
	needRedis(t)
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	repeat := pageURL()
	for i := range 20 {
		page := pageURL()
		if i == 0 {
			page = repeat
		}
		w := h.bind(u, c, bindBody(page))
		require.Equal(t, http.StatusOK, w.Code, "bind %d: %s", i+1, w.Body.String())
		if i%5 == 0 {
			w = h.bind(u, c, bindBody(repeat)) // a repeat of an existing binding is free
			require.Equal(t, http.StatusOK, w.Code, "repeat after bind %d: %s", i+1, w.Body.String())
		}
	}
	before := h.sources(c)
	require.Equal(t, 20, before)
	w := h.bind(u, c, bindBody(repeat))
	require.Equal(t, http.StatusOK, w.Code, "a repeat at the limit is still 200 (E27): %s", w.Body.String())
	w = h.bind(u, c, bindBody(pageURL()))
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	e := errorOf(t, w)
	require.Equal(t, "BIND_RATE_LIMITED", e.Code)
	require.Equal(t, "确认次数过多，请稍后再试", e.Message)
	require.Equal(t, "3600", w.Header().Get("Retry-After"))
	require.Equal(t, before, h.sources(c), "the 21st confirm binds nothing")

	require.Equal(t, http.StatusOK, h.bind(h.user(), c, bindBody(pageURL())).Code, "another user")
	h.clk.Advance(time.Hour)
	require.Equal(t, http.StatusOK, h.bind(u, c, bindBody(pageURL())).Code, "the window moved on")
}

// TestFR_PL_5_E28_ParallelAtTheLimit_Integration: 50 parallel confirms of one user (different pages) let exactly 20
// through; the others are 429 and store nothing.
func TestFR_PL_5_E28_ParallelAtTheLimit_Integration(t *testing.T) {
	needRedis(t)
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	var ok, limited atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch w := h.bind(u, c, bindBody(pageURL())); w.Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
			default:
				t.Errorf("status %d: %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int64(20), ok.Load())
	require.Equal(t, int64(30), limited.Load())
	require.Equal(t, 20, h.sources(c))
	require.Len(t, h.boundEvents(c), 20)
}

// TestFR_PL_5_E28_RefusalsNotCounted_Integration: an invalid body, an unknown claim and a folded claim use no quota.
func TestFR_PL_5_E28_RefusalsNotCounted_Integration(t *testing.T) {
	needRedis(t)
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	folded := testenv.NewClaim(t, h.pool, h.user(), true).ID
	for range 10 {
		require.Equal(t, http.StatusBadRequest, h.bind(u, c, map[string]any{"url": "ftp://x/y", "via": "manual"}).Code)
		require.Equal(t, http.StatusNotFound, h.bind(u, ids.NewULID(), bindBody(pageURL())).Code)
		require.Equal(t, http.StatusNotFound, h.bind(u, folded, bindBody(pageURL())).Code)
	}
	for i := range 20 {
		require.Equal(t, http.StatusOK, h.bind(u, c, bindBody(pageURL())).Code, "bind %d", i+1)
	}
	require.Equal(t, http.StatusTooManyRequests, h.bind(u, c, bindBody(pageURL())).Code)
}

// TestFR_PL_5_E28_RedisDown_Integration: with Redis failing, binding still works (PostgreSQL is the source of truth)
// and the limiter falls back to the in-process window at half the limit (architecture 11.3: stricter on writes).
func TestFR_PL_5_E28_RedisDown_Integration(t *testing.T) {
	pool := testenv.PG(t)
	// Nothing listens on this address: every command fails (the host Redis cannot be stopped from the sandbox).
	down := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = down.Close() })
	_, n := testenv.Redis(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Pool: pool, Redis: down, NS: n, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
		Users: account.Directory{}, Votes: votesAdapter{},
	})})
	h := &harness{t: t, pool: pool, clk: clk, e: e}
	u := h.user()
	c := testenv.NewClaim(t, pool, h.user(), false).ID
	for i := range FallbackLimit(20) {
		w := h.bind(u, c, bindBody(pageURL()))
		require.Equal(t, http.StatusOK, w.Code, "bind %d: %s", i+1, w.Body.String())
	}
	w := h.bind(u, c, bindBody(pageURL()))
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.Equal(t, "BIND_RATE_LIMITED", errorOf(t, w).Code)
	require.Equal(t, int(FallbackLimit(20)), h.sources(c))
}

// TestFR_PL_5_E34_FoldedClaim_Integration: binding to a folded claim is 409 CLAIM_FOLDED for its author and 404 for
// anyone else; an unknown or malformed id is 404; nothing is stored.
func TestFR_PL_5_E34_FoldedClaim_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	author, other := h.user(), h.user()
	folded := testenv.NewClaim(t, h.pool, author, true).ID
	w := h.bind(author, folded, bindBody(pageURL()))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "CLAIM_FOLDED", errorOf(t, w).Code)
	w = h.bind(other, folded, bindBody(pageURL()))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, "NOT_FOUND", errorOf(t, w).Code)
	require.Equal(t, http.StatusNotFound, h.bind(other, ids.NewULID(), bindBody(pageURL())).Code)
	require.Equal(t, http.StatusNotFound, h.bind(other, "not-a-ulid", bindBody(pageURL())).Code)
	require.Zero(t, h.sources(folded))
	require.Empty(t, h.boundEvents(folded))
}

// TestFR_PL_5_E34_FoldAfterPreCheck_Integration: a fold that commits between the pre-check and the transaction is
// seen again inside the transaction: the author gets 409 and nothing is bound.
func TestFR_PL_5_E34_FoldAfterPreCheck_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	ctx := context.Background()
	author := h.user()
	c := testenv.NewClaim(t, h.pool, author, false).ID
	svc := NewService(Deps{Pool: h.pool, Clock: h.clk, Users: account.Directory{}})
	n, err := lookup.NormalizeURL(pageURL(), nil)
	require.NoError(t, err)
	bound, err := svc.bindable(ctx, c, author, n.URLHash)
	require.NoError(t, err, "not folded yet")
	require.False(t, bound)
	_, err = h.pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, c)
	require.NoError(t, err)
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = svc.Bind(ctx, tx, c, author, n, h.clk.Now())
	require.ErrorIs(t, err, errClaimFolded)
}

// TestFR_PL_5_E34_FoldWaitsForBind_Integration: while a bind's transaction is open (claims row FOR SHARE), a fold of
// that claim blocks; it completes only after the bind commits, so a binding is never added to an already folded claim.
func TestFR_PL_5_E34_FoldWaitsForBind_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	ctx := context.Background()
	author := h.user()
	c := testenv.NewClaim(t, h.pool, author, false).ID
	svc := NewService(Deps{Pool: h.pool, Clock: h.clk, Users: account.Directory{}})
	n, err := lookup.NormalizeURL(pageURL(), nil)
	require.NoError(t, err)
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	inserted, err := svc.Bind(ctx, tx, c, author, n, h.clk.Now())
	require.NoError(t, err)
	require.True(t, inserted)

	folded := make(chan error, 1)
	go func() {
		_, err := h.pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, c)
		folded <- err
	}()
	select {
	case err := <-folded:
		t.Fatalf("the fold did not wait for the open bind (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-folded:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the fold did not finish after the bind committed")
	}
	require.Equal(t, 1, h.sources(c), "the binding committed before the fold")
}

// TestFR_PL_5_E14_GuestAndBannedRefused_Integration: without a token the confirm is 401 and binds nothing (E14: the
// client shows the login prompt); a banned account gets 403 ACCOUNT_BANNED.
func TestFR_PL_5_E14_GuestAndBannedRefused_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	w := h.bind("", c, bindBody(pageURL()))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	require.Equal(t, "LOGIN_REQUIRED", errorOf(t, w).Code, "E14: the client shows the login prompt")
	banned := h.user()
	h.accts.Ban(banned)
	w = h.bind(banned, c, bindBody(pageURL()))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, "ACCOUNT_BANNED", errorOf(t, w).Code)
	require.Zero(t, h.sources(c))
}

// TestFR_PL_5_PoolOfTwo_Integration (AGENTS.md §8): 12 parallel confirms on a pool of 2 connections finish (no
// second connection is taken inside the transaction); 6 pages, each confirmed twice, give 6 rows.
func TestFR_PL_5_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	users := []string{h.user(), h.user()}
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	pages := make([]string, 6)
	for i := range pages {
		pages[i] = pageURL()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := h.bind(users[i%2], c, bindBody(pages[i/2])); w.Code != http.StatusOK {
				t.Errorf("bind %d: %d %s", i, w.Code, w.Body.String())
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("binds did not finish on a pool of 2: a second connection was taken inside a transaction")
	}
	require.Equal(t, 6, h.sources(c))
	require.Len(t, h.boundEvents(c), 6)
}

// TestFR_PL_5_InvalidatesLookupCache_Integration: a successful confirm deletes yt:lookup:<url_hash> and bumps its
// generation, also when the pair was already bound (a racing confirm may answer before the first one's delete).
func TestFR_PL_5_InvalidatesLookupCache_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	page := pageURL()
	norm, err := lookup.NormalizeURL(page, nil)
	require.NoError(t, err)
	ctx := context.Background()
	key := lookup.CacheKey(n, norm.URLHash)
	t.Cleanup(func() { _ = rdb.Del(ctx, key, lookup.GenKey(n, norm.URLHash)).Err() })
	seen := map[string]bool{}
	for i := range 2 {
		require.NoError(t, rdb.Set(ctx, key, "[]", time.Minute).Err())
		require.Equal(t, http.StatusOK, h.bind(u, c, bindBody(page)).Code)
		exists, err := rdb.Exists(ctx, key).Result()
		require.NoError(t, err)
		require.Zero(t, exists, "confirm %d deleted the cached list", i+1)
		gen, err := rdb.Get(ctx, lookup.GenKey(n, norm.URLHash)).Result()
		require.NoError(t, err)
		require.False(t, seen[gen], "confirm %d set a new generation (a fresh ULID, never a repeat)", i+1)
		seen[gen] = true
	}
}

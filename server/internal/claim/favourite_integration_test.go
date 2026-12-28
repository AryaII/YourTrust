//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeBounties is a BountyChecker over a fixed set of ids; it reads on the transaction it is given, so a call made
// outside the idempotency transaction (or on a closed one) fails the test.
type fakeBounties struct {
	known  map[string]bool
	claims map[string]string // bounty → claim, for BountyClaims (a bounty not here has no claim to give)
}

func (f fakeBounties) BountyExists(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return false, err
	}
	return f.known[id], nil
}

func (f fakeBounties) BountyClaims(ctx context.Context, tx pgx.Tx, bountyIDs []string) (map[string]string, error) {
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, id := range bountyIDs {
		if c, ok := f.claims[id]; ok {
			out[id] = c
		}
	}
	return out, nil
}

type favHarness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	e     *gin.Engine
	accts *authtest.Accounts
}

func newFavHarness(t *testing.T, maxConns int32, b BountyChecker) *favHarness {
	t.Helper()
	pool := testenv.PG(t)
	if maxConns > 0 {
		cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
	}
	rdb, n := testenv.Redis(t)
	log := logging.NewTo(io.Discard, "api-server", "error")
	accts := &authtest.Accounts{}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}, Gates: authtest.Gates(accts), Log: log,
		Users: account.Directory{}, Votes: votesAdapter{}, Bounties: b,
	})})
	return &favHarness{t: t, pool: pool, e: e, accts: accts}
}

// do makes no require call (t.Errorf only), so concurrent tests may call it from their goroutines.
func (h *favHarness) do(method, path, user, key string, body any) *httptest.ResponseRecorder {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Errorf("marshal body: %v", err)
		}
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *favHarness) add(user, key, targetType, targetID string) *httptest.ResponseRecorder {
	if key == "" {
		key = "k-" + ids.NewULID()
	}
	return h.do(http.MethodPost, "/api/v1/favourites", user, key, map[string]any{"target_type": targetType, "target_id": targetID})
}

func (h *favHarness) rows(user string) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT count(*) FROM favourites WHERE user_id = $1`, user).Scan(&n))
	return n
}

func decodeFav(t *testing.T, w *httptest.ResponseRecorder) oapi.Favourite {
	t.Helper()
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "Favourite", w.Body.Bytes())
	var f oapi.Favourite
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &f))
	return f
}

func (h *favHarness) myFavourite(user, claimID string) *string {
	w := h.do(http.MethodGet, "/api/v1/claims/"+claimID, user, "", nil)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	var d oapi.ClaimDetail
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &d))
	require.Contains(h.t, w.Body.String(), `"my_favourite_id"`)
	return d.MyFavouriteId
}

// TestFR_CL_7_SaveListShowRemove_Integration: a saved claim is listed under 我的收藏 and its id is the claim page's
// my_favourite_id; after removeFavourite both are gone. A guest's claim page has my_favourite_id null.
func TestFR_CL_7_SaveListShowRemove_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	c := testenv.NewClaim(t, h.pool, testenv.NewUser(t, h.pool, "human"), false).ID

	require.Nil(t, h.myFavourite(u, c))
	f := decodeFav(t, h.add(u, "", FavouriteClaim, c))
	require.Equal(t, oapi.FavouriteTargetType("claim"), f.TargetType)
	require.Equal(t, c, f.TargetId)

	w := h.do(http.MethodGet, "/api/v1/favourites", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "FavouritePage", w.Body.Bytes())
	var p oapi.FavouritePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 1)
	require.Equal(t, f.Id, p.Items[0].Id)
	require.Equal(t, 1, *p.Total)
	require.False(t, p.HasMore)

	got := h.myFavourite(u, c)
	require.NotNil(t, got)
	require.Equal(t, f.Id, *got)
	require.Nil(t, h.myFavourite("", c), "guest: null")
	require.Nil(t, h.myFavourite(testenv.NewUser(t, h.pool, "human"), c), "another user: null")

	w = h.do(http.MethodDelete, "/api/v1/favourites/"+f.Id, u, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"ok":true}`, w.Body.String())
	require.Nil(t, h.myFavourite(u, c))
	require.Equal(t, 0, h.rows(u))
	w = h.do(http.MethodGet, "/api/v1/favourites", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	schemaCheck(t, "FavouritePage", w.Body.Bytes())
	require.Contains(t, w.Body.String(), `"items":[]`, "an empty list is [] (not null)")

	w = h.do(http.MethodDelete, "/api/v1/favourites/"+f.Id, u, "", nil)
	require.Equal(t, http.StatusNotFound, w.Code, "a second remove: 404")
}

// TestFR_CL_7_SaveTwiceOneRow_Integration: 重复收藏不产生重复记录. A second save with another key answers 201 with the
// first row; a replay of a key answers the stored response; a key reused for another target is 422.
func TestFR_CL_7_SaveTwiceOneRow_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	c := testenv.NewClaim(t, h.pool, u, false).ID
	key := "k-" + ids.NewULID()
	first := h.add(u, key, FavouriteClaim, c)
	f := decodeFav(t, first)

	again := decodeFav(t, h.add(u, "", FavouriteClaim, c))
	require.Equal(t, f, again, "another key: the first row")
	require.Equal(t, 1, h.rows(u))

	w := h.add(u, key, FavouriteClaim, c)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.JSONEq(t, first.Body.String(), w.Body.String())

	w = h.add(u, key, FavouriteClaim, testenv.NewClaim(t, h.pool, u, false).ID)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Contains(t, w.Body.String(), "IDEMPOTENCY_KEY_REUSED")
	require.Equal(t, 1, h.rows(u))

	w = h.do(http.MethodPost, "/api/v1/favourites", u, "", map[string]any{"target_type": "claim", "target_id": c})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "IDEMPOTENCY_KEY_REQUIRED")
}

// TestFR_CL_7_ConcurrentSavesOneWinner_Integration: 12 saves of one target with 12 keys at once, on a pool of 2
// connections (AGENTS.md §8): every answer is 201 with the same id, and one row exists.
func TestFR_CL_7_ConcurrentSavesOneWinner_Integration(t *testing.T) {
	h := newFavHarness(t, 2, nil)
	u := testenv.NewUser(t, h.pool, "human")
	c := testenv.NewClaim(t, h.pool, u, false).ID
	const n = 12
	codes := make([]int, n)
	bodies := make([][]byte, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.add(u, "", FavouriteClaim, c)
			codes[i], bodies[i] = w.Code, w.Body.Bytes()
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("addFavourite deadlocked on a pool of 2 connections")
	}
	var id string
	for i := range n {
		require.Equal(t, http.StatusCreated, codes[i], string(bodies[i]))
		var f oapi.Favourite
		require.NoError(t, json.Unmarshal(bodies[i], &f))
		if id == "" {
			id = f.Id
		}
		require.Equal(t, id, f.Id)
	}
	require.Equal(t, 1, h.rows(u))
}

// TestFR_CL_7_Targets_Integration: an unknown claim, someone else's folded claim and an unknown bounty are 400 on
// target_id and write nothing; the creator may save their own folded claim (they can see it); a known bounty saves,
// and the check runs on the idempotency transaction.
func TestFR_CL_7_Targets_Integration(t *testing.T) {
	bountyID := ids.NewULID()
	h := newFavHarness(t, 0, fakeBounties{known: map[string]bool{bountyID: true}})
	u := testenv.NewUser(t, h.pool, "human")
	other := testenv.NewUser(t, h.pool, "human")
	folded := testenv.NewClaim(t, h.pool, other, true).ID
	own := testenv.NewClaim(t, h.pool, u, true).ID

	for name, tc := range map[string][2]string{
		"unknown claim":          {FavouriteClaim, ids.NewULID()},
		"folded claim of others": {FavouriteClaim, folded},
		"unknown bounty":         {FavouriteBounty, ids.NewULID()},
		"a claim id as a bounty": {FavouriteBounty, own},
	} {
		w := h.add(u, "", tc[0], tc[1])
		require.Equal(t, http.StatusBadRequest, w.Code, name)
		require.Contains(t, w.Body.String(), `"field":"target_id"`, name)
	}
	require.Equal(t, 0, h.rows(u))

	decodeFav(t, h.add(u, "", FavouriteClaim, own))
	b := decodeFav(t, h.add(u, "", FavouriteBounty, bountyID))
	require.Equal(t, oapi.FavouriteTargetType("bounty"), b.TargetType)
	require.Equal(t, 2, h.rows(u))
}

// TestFR_CL_7_NoBountiesWired_Integration: without a BountyChecker (module tests) no bounty can be saved.
func TestFR_CL_7_NoBountiesWired_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	require.Equal(t, http.StatusBadRequest, h.add(u, "", FavouriteBounty, ids.NewULID()).Code)
}

// TestFR_CL_7_OnlyOwnRows_Integration: removeFavourite of another user's row is 404 and the row stays; the list shows
// only the caller's rows; a malformed id is 404.
func TestFR_CL_7_OnlyOwnRows_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	a := testenv.NewUser(t, h.pool, "human")
	b := testenv.NewUser(t, h.pool, "human")
	c := testenv.NewClaim(t, h.pool, a, false).ID
	fa := decodeFav(t, h.add(a, "", FavouriteClaim, c))
	decodeFav(t, h.add(b, "", FavouriteClaim, c))

	w := h.do(http.MethodDelete, "/api/v1/favourites/"+fa.Id, b, "", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Equal(t, 1, h.rows(a))
	require.Equal(t, http.StatusNotFound, h.do(http.MethodDelete, "/api/v1/favourites/nope", a, "", nil).Code)

	w = h.do(http.MethodGet, "/api/v1/favourites", b, "", nil)
	var p oapi.FavouritePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 1)
	require.NotEqual(t, fa.Id, p.Items[0].Id)
}

// TestFR_CL_7_PagingNewestFirst_Integration: newest first, page_size 2 of 3 → has_more; page 2 has the oldest; a bad
// page_size is 400.
func TestFR_CL_7_PagingNewestFirst_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	var saved []string
	for range 3 {
		f := decodeFav(t, h.add(u, "", FavouriteClaim, testenv.NewClaim(t, h.pool, u, false).ID))
		saved = append(saved, f.Id)
	}
	_, err := h.pool.Exec(context.Background(), `UPDATE favourites SET created_at = now() - make_interval(mins => $2) WHERE id = $1`, saved[0], 3)
	require.NoError(t, err)
	_, err = h.pool.Exec(context.Background(), `UPDATE favourites SET created_at = now() - make_interval(mins => $2) WHERE id = $1`, saved[1], 2)
	require.NoError(t, err)

	page := func(q string) oapi.FavouritePage {
		w := h.do(http.MethodGet, "/api/v1/favourites?"+q, u, "", nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var p oapi.FavouritePage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		return p
	}
	p1 := page("page=1&page_size=2")
	require.Len(t, p1.Items, 2)
	require.Equal(t, saved[2], p1.Items[0].Id)
	require.Equal(t, saved[1], p1.Items[1].Id)
	require.True(t, p1.HasMore)
	require.Equal(t, 3, *p1.Total)
	p2 := page("page=2&page_size=2")
	require.Len(t, p2.Items, 1)
	require.Equal(t, saved[0], p2.Items[0].Id)
	require.False(t, p2.HasMore)

	require.Equal(t, http.StatusBadRequest, h.do(http.MethodGet, "/api/v1/favourites?page_size=51", u, "", nil).Code)
}

// TestFR_CL_7_GuestAndBanned_Integration: a guest gets 401 LOGIN_REQUIRED on all three; a banned account gets 403
// ACCOUNT_BANNED on save and remove and may still read its list.
func TestFR_CL_7_GuestAndBanned_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	c := testenv.NewClaim(t, h.pool, u, false).ID
	f := decodeFav(t, h.add(u, "", FavouriteClaim, c))

	for _, w := range []*httptest.ResponseRecorder{
		h.do(http.MethodGet, "/api/v1/favourites", "", "", nil),
		h.add("", "", FavouriteClaim, c),
		h.do(http.MethodDelete, "/api/v1/favourites/"+f.Id, "", "", nil),
	} {
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Contains(t, w.Body.String(), "LOGIN_REQUIRED")
	}

	h.accts.Ban(u)
	for _, w := range []*httptest.ResponseRecorder{
		h.add(u, "", FavouriteClaim, testenv.NewClaim(t, h.pool, u, false).ID),
		h.do(http.MethodDelete, "/api/v1/favourites/"+f.Id, u, "", nil),
	} {
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "ACCOUNT_BANNED")
	}
	require.Equal(t, 1, h.rows(u))
	require.Equal(t, http.StatusOK, h.do(http.MethodGet, "/api/v1/favourites", u, "", nil).Code)
}

// TestFR_CL_7_Titles_Integration (CI-B-023 (4)): each row carries the title, so 我的收藏 needs no request per row: a
// claim row the claim's title, a bounty row the title of the bounty's claim (from module bounty, on the read's
// transaction). No title for a bounty whose claim module bounty does not give, nor for a claim folded after it was
// saved by someone who is not its creator (the claim page is 404 for them); the creator still sees their own.
func TestFR_CL_7_Titles_Integration(t *testing.T) {
	ctx := context.Background()
	pool := testenv.PG(t)
	other := testenv.NewUser(t, pool, "human")
	u := testenv.NewUser(t, pool, "human")
	plain := testenv.NewClaim(t, pool, other, false)
	ofBounty := testenv.NewClaim(t, pool, other, false)
	laterFolded := testenv.NewClaim(t, pool, other, false)
	ownFolded := testenv.NewClaim(t, pool, u, true)
	withClaim, withoutClaim := ids.NewULID(), ids.NewULID()
	h := newFavHarness(t, 0, fakeBounties{
		known:  map[string]bool{withClaim: true, withoutClaim: true},
		claims: map[string]string{withClaim: ofBounty.ID},
	})

	want := map[string]*string{}
	for _, s := range []struct {
		typ, target string
		title       *string
	}{
		{FavouriteClaim, plain.ID, &plain.Title},
		{FavouriteBounty, withClaim, &ofBounty.Title},
		{FavouriteBounty, withoutClaim, nil},
		{FavouriteClaim, laterFolded.ID, nil},
		{FavouriteClaim, ownFolded.ID, &ownFolded.Title},
	} {
		f := decodeFav(t, h.add(u, "", s.typ, s.target))
		want[f.Id] = s.title
	}
	_, err := h.pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, laterFolded.ID)
	require.NoError(t, err)

	w := h.do(http.MethodGet, "/api/v1/favourites", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "FavouritePage", w.Body.Bytes())
	var p oapi.FavouritePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, len(want))
	for _, it := range p.Items {
		require.Equal(t, want[it.Id], it.Title, "favourite %s (%s %s)", it.Id, it.TargetType, it.TargetId)
	}
	require.NotContains(t, w.Body.String(), laterFolded.Title, "a folded claim's title is not shown to others")
}

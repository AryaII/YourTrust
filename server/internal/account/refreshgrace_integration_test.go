//go:build integration

package account

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The grace time of a spent refresh token (CI-O-014, docs/conventions.md §7): presented again within refreshGrace
// after a refresh first used it, the token gets a new pair; later, or after logout revoked it, it is 401.

// webSession registers a user and logs in with X-YT-Client: web; it returns the cookie's token and the user id.
func (h *harness) webSession() (cookie, userID string) {
	h.t.Helper()
	email, _, nick := uniq()
	require.Equal(h.t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	w := h.webLogin(email)
	return requireSet(h.t, w, h.refreshMaxAge()), decodeTo[tokenPair](h.t, w).User.ID
}

// bodySession registers a user without the header and returns its pair (the refresh token in the body).
func (h *harness) bodySession() tokenPair {
	h.t.Helper()
	email, _, nick := uniq()
	return decodeTo[tokenPair](h.t, h.register(email, "", nick, "secret123"))
}

// TestFR_AC_1_RefreshGraceLostAnswer_Integration: a refresh whose answer the client never uses, then a second refresh
// with the same token: 200 with a new pair (before CI-O-014: 401, and the user was signed out). In cookie mode the
// second answer sets the cookie.
func TestFR_AC_1_RefreshGraceLostAnswer_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()

	t.Run("body mode", func(t *testing.T) {
		tp := h.bodySession()
		require.Equal(t, http.StatusOK, h.refresh(tp.RefreshToken).Code) // the answer is lost
		h.clk.Advance(3 * time.Second)
		w := h.refresh(tp.RefreshToken)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		again := decodeTo[tokenPair](t, w)
		assert.NotEqual(t, tp.RefreshToken, again.RefreshToken)
		_, err := h.verifier.Verify(context.Background(), again.AccessToken)
		require.NoError(t, err)
		requireNoCookie(t, w)
		assert.Equal(t, http.StatusOK, h.refresh(again.RefreshToken).Code, "the pair of the grace answer works")
	})

	t.Run("cookie mode", func(t *testing.T) {
		ck, _ := h.webSession()
		require.Equal(t, http.StatusOK, h.cookieRefresh(ck).Code) // the answer (and its Set-Cookie) is lost
		h.clk.Advance(3 * time.Second)
		w := h.cookieRefresh(ck)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		next := requireSet(t, w, maxAge)
		assert.NotEqual(t, ck, next)
		assert.Equal(t, "", decodeTo[tokenPair](t, w).RefreshToken, "a cookie token is never in the body")
		assert.Equal(t, http.StatusOK, h.cookieRefresh(next).Code, "the cookie of the grace answer works")
	})
}

// TestFR_AC_1_RefreshGraceBoundary_Integration: exactly refreshGrace after the first use the token still passes; just
// after it, 401 UNAUTHENTICATED, and in cookie mode the cookie is kept (CI-B-033 (4)). A presentation inside the grace
// time does not move its start: the grace is counted from the first use.
func TestFR_AC_1_RefreshGraceBoundary_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	require.Equal(t, 10*time.Second, refreshGrace, "CI-O-014: 10 seconds")

	t.Run("body mode", func(t *testing.T) {
		at := h.bodySession()
		require.Equal(t, http.StatusOK, h.refresh(at.RefreshToken).Code)
		h.clk.Advance(refreshGrace)
		assert.Equal(t, http.StatusOK, h.refresh(at.RefreshToken).Code, "at 10 s")

		after := h.bodySession()
		require.Equal(t, http.StatusOK, h.refresh(after.RefreshToken).Code)
		h.clk.Advance(refreshGrace + time.Millisecond)
		w := h.refresh(after.RefreshToken)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "just after 10 s")
		assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))

		from := h.bodySession()
		require.Equal(t, http.StatusOK, h.refresh(from.RefreshToken).Code)
		h.clk.Advance(6 * time.Second)
		require.Equal(t, http.StatusOK, h.refresh(from.RefreshToken).Code, "inside the grace time")
		h.clk.Advance(6 * time.Second)
		assert.Equal(t, http.StatusUnauthorized, h.refresh(from.RefreshToken).Code, "12 s after the first use")
	})

	t.Run("cookie mode", func(t *testing.T) {
		at, _ := h.webSession()
		require.Equal(t, http.StatusOK, h.cookieRefresh(at).Code)
		h.clk.Advance(refreshGrace)
		w := h.cookieRefresh(at)
		require.Equal(t, http.StatusOK, w.Code, "at 10 s")
		requireSet(t, w, h.refreshMaxAge())

		after, _ := h.webSession()
		require.Equal(t, http.StatusOK, h.cookieRefresh(after).Code)
		h.clk.Advance(refreshGrace + time.Millisecond)
		w = h.cookieRefresh(after)
		require.Equal(t, http.StatusUnauthorized, w.Code, "just after 10 s")
		assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))
		requireNoCookie(t, w) // spent: the cookie may already be another tab's new one
	})
}

// TestFR_AC_1_RefreshGraceNotAfterLogout_Integration: a token revoked by logout has no grace: refused at once, also
// when a refresh used it a moment before (logout overwrites the refresh's mark), and in cookie mode.
func TestFR_AC_1_RefreshGraceNotAfterLogout_Integration(t *testing.T) {
	h := newHarness(t, opts{})

	t.Run("never refreshed", func(t *testing.T) {
		tp := h.bodySession()
		w := h.do(http.MethodPost, "/api/v1/auth/logout", tp.AccessToken, map[string]any{"refresh_token": tp.RefreshToken})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, http.StatusUnauthorized, h.refresh(tp.RefreshToken).Code)
	})

	t.Run("within 10 s of a refresh, body mode", func(t *testing.T) {
		tp := h.bodySession()
		w := h.refresh(tp.RefreshToken)
		require.Equal(t, http.StatusOK, w.Code)
		next := decodeTo[tokenPair](t, w)
		h.clk.Advance(time.Second)
		// the client logs out with the token it still holds (the answer above was lost)
		w = h.do(http.MethodPost, "/api/v1/auth/logout", next.AccessToken, map[string]any{"refresh_token": tp.RefreshToken})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		h.clk.Advance(time.Second)
		w = h.refresh(tp.RefreshToken)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "logout ends the grace")
		assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))
	})

	t.Run("within 10 s of a refresh, cookie mode", func(t *testing.T) {
		ck, _ := h.webSession()
		w := h.cookieRefresh(ck)
		require.Equal(t, http.StatusOK, w.Code)
		access := decodeTo[tokenPair](t, w).AccessToken
		w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web", cookie: ck})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		requireCleared(t, w)
		w = h.cookieRefresh(ck)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "logout ends the grace")
		requireNoCookie(t, w)
	})
}

// TestFR_AC_1_RefreshGraceBanned_Integration: a user banned between the two refreshes is refused inside the grace
// time too (403 ACCOUNT_BANNED; cookie mode clears the cookie).
func TestFR_AC_1_RefreshGraceBanned_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	ban := func(userID string) {
		_, err := h.pool.Exec(context.Background(), "UPDATE users SET status = 'banned' WHERE id = $1", userID)
		require.NoError(t, err)
	}

	tp := h.bodySession()
	require.Equal(t, http.StatusOK, h.refresh(tp.RefreshToken).Code)
	ban(tp.User.ID)
	w := h.refresh(tp.RefreshToken)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "ACCOUNT_BANNED", errCode(t, w))

	ck, id := h.webSession()
	require.Equal(t, http.StatusOK, h.cookieRefresh(ck).Code)
	ban(id)
	w = h.cookieRefresh(ck)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	requireCleared(t, w)
}

// TestFR_AC_1_RefreshGraceClientGaveUp_Integration: the request's context is cancelled right after the token was
// marked as used (a client that closed the page while the refresh loaded). The request fails and issues no pair; the
// same token presented again within the grace time gets one, so the user stays signed in.
func TestFR_AC_1_RefreshGraceClientGaveUp_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	tp := h.bodySession()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.rdb.AddHook(cancelAfterDenylistWrite{cancel: cancel, prefix: h.ns.RedisKey("jwt", "revoked", "")})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh",
		strings.NewReader(`{"refresh_token":"`+tp.RefreshToken+`"}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, r)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, "the next database read fails: the client is gone (httpx)")
	assert.NotContains(t, w.Body.String(), "access_token")
	t.Logf("cancelled after the denylist write: HTTP %d %s", w.Code, w.Body.String())

	again := h.refresh(tp.RefreshToken)
	require.Equal(t, http.StatusOK, again.Code, again.Body.String())
}

// cancelAfterDenylistWrite cancels a request's context right after a SET on the refresh denylist returned.
type cancelAfterDenylistWrite struct {
	cancel context.CancelFunc
	prefix string
}

func (cancelAfterDenylistWrite) DialHook(next goredis.DialHook) goredis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (c cancelAfterDenylistWrite) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		err := next(ctx, cmd)
		if args := cmd.Args(); strings.EqualFold(cmd.Name(), "set") && len(args) > 1 {
			if k, ok := args[1].(string); ok && strings.HasPrefix(k, c.prefix) {
				c.cancel()
			}
		}
		return err
	}
}

func (cancelAfterDenylistWrite) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return next
}

// concurrently runs send n times at once and returns the answers in no particular order.
func concurrently(n int, send func() *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	ws := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range ws {
		wg.Add(1)
		go func() { defer wg.Done(); ws[i] = send() }()
	}
	wg.Wait()
	return ws
}

// TestFR_AC_1_RefreshGraceConcurrent_Integration: 12 body-mode refreshes with one token at the same moment, on a pool
// of 2, all succeed (CI-O-014; before it exactly one won and 11 were 401), each with its own new pair, and every new
// refresh token works. Cookie mode: TestFR_AC_1_CookieModeConcurrentRefresh_Integration.
func TestFR_AC_1_RefreshGraceConcurrent_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	tp := h.bodySession()
	seen := map[string]bool{}
	for _, w := range concurrently(12, func() *httptest.ResponseRecorder { return h.refresh(tp.RefreshToken) }) {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		next := decodeTo[tokenPair](t, w).RefreshToken
		seen[next] = true
		require.Equal(t, http.StatusOK, h.refresh(next).Code, "each new token works")
	}
	assert.Len(t, seen, 12, "12 different new tokens")
}

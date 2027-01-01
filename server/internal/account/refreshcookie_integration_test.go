//go:build integration

package account

// CI-O-012 (2), docs/conventions.md §7: the refresh token by HttpOnly cookie (website) or in the body (extension).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// creq is one request of these tests: client is the X-YT-Client value ("" = no header), cookie the yt_rt value
// ("" = no cookie), body nil (no body), a string (raw) or a value (JSON).
type creq struct {
	method, path, bearer, client, cookie string
	body                                 any
}

func (h *harness) send(q creq) *httptest.ResponseRecorder {
	var raw []byte
	switch b := q.body.(type) {
	case nil:
	case string:
		raw = []byte(b)
	default:
		var err error
		raw, err = json.Marshal(b)
		if err != nil {
			h.t.Errorf("marshal body: %v", err)
		}
	}
	r := httptest.NewRequest(q.method, q.path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "192.0.2.77:4000"
	if q.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.client != "" {
		r.Header.Set(ClientHeader, q.client)
	}
	if q.cookie != "" {
		r.AddCookie(&http.Cookie{Name: RefreshCookie, Value: q.cookie})
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, r)
	return w
}

func (h *harness) webLogin(email string) *httptest.ResponseRecorder {
	return h.send(creq{method: http.MethodPost, path: "/api/v1/auth/login", client: "web",
		body: map[string]any{"account": email, "password": "secret123"}})
}

func (h *harness) cookieRefresh(cookie string) *httptest.ResponseRecorder {
	return h.send(creq{method: http.MethodPost, path: "/api/v1/auth/refresh", client: "web", cookie: cookie,
		body: map[string]any{"refresh_token": ""}})
}

// refreshMaxAge is auth.refresh_ttl_days in seconds.
func (h *harness) refreshMaxAge() int {
	n, err := params.New(h.pool, clock.Real{}).Int(context.Background(), "auth.refresh_ttl_days")
	require.NoError(h.t, err)
	return int(n) * 24 * 3600
}

// setCookie returns the one yt_rt Set-Cookie header of w and its value; it fails on more than one Set-Cookie.
func setCookie(t *testing.T, w *httptest.ResponseRecorder) (header, value string) {
	t.Helper()
	hs := w.Header().Values("Set-Cookie")
	require.Len(t, hs, 1, "exactly one Set-Cookie")
	name, rest, ok := strings.Cut(hs[0], "=")
	require.True(t, ok)
	require.Equal(t, RefreshCookie, name)
	value, _, _ = strings.Cut(rest, ";")
	return hs[0], value
}

// requireSet checks the cookie carries exactly the five attributes of CI-O-012 (2) and returns its token.
func requireSet(t *testing.T, w *httptest.ResponseRecorder, maxAge int) string {
	t.Helper()
	hdr, tok := setCookie(t, w)
	require.NotEmpty(t, tok)
	require.Equal(t, RefreshCookie+"="+tok+"; Path=/api/v1/auth; Max-Age="+strconv.Itoa(maxAge)+"; HttpOnly; Secure; SameSite=Strict", hdr)
	return tok
}

// requireCleared checks the cookie is expired with the same name, path and attributes.
func requireCleared(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	hdr, _ := setCookie(t, w)
	require.Equal(t, RefreshCookie+"=; Path=/api/v1/auth; Max-Age=0; HttpOnly; Secure; SameSite=Strict", hdr)
}

func requireNoCookie(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require.Empty(t, w.Header().Values("Set-Cookie"), "the cookie is not touched")
}

// TestFR_AC_1_CookieModeLoginRegister_Integration: login and register with X-YT-Client: web set yt_rt with exactly
// HttpOnly, Secure, SameSite=Strict, Path=/api/v1/auth and Max-Age = the refresh lifetime, and answer refresh_token "".
// Without the header or with plugin: no cookie, the token in the body. Another value: 400 and nothing created.
func TestFR_AC_1_CookieModeLoginRegister_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/register", client: "web",
		body: map[string]any{"nickname": nick, "email": email, "password": "secret123", "channel": "web"}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	tok := requireSet(t, w, maxAge)
	tp := decodeTo[tokenPair](t, w)
	assert.Equal(t, "", tp.RefreshToken, "the body holds the empty string")
	assert.NotEmpty(t, tp.AccessToken)
	assert.NotContains(t, w.Body.String(), tok)
	_, err := (&Tokens{Secret: testSecret, Clock: h.clk}).ParseRefresh(tok)
	require.NoError(t, err, "the cookie holds a refresh token")

	w = h.webLogin(email)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	tok = requireSet(t, w, maxAge)
	assert.Equal(t, "", decodeTo[tokenPair](t, w).RefreshToken)
	assert.NotContains(t, w.Body.String(), tok)

	for _, client := range []string{"", "plugin"} {
		w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/login", client: client,
			body: map[string]any{"account": email, "password": "secret123"}})
		require.Equal(t, http.StatusOK, w.Code, "%q: %s", client, w.Body.String())
		requireNoCookie(t, w)
		assert.NotEmpty(t, decodeTo[tokenPair](t, w).RefreshToken, "%q: body mode", client)
	}
	e2, _, n2 := uniq()
	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/register", client: "plugin",
		body: map[string]any{"nickname": n2, "email": e2, "password": "secret123", "channel": "plugin"}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	requireNoCookie(t, w)
	assert.NotEmpty(t, decodeTo[tokenPair](t, w).RefreshToken)

	e3, _, n3 := uniq()
	for _, path := range []string{"/api/v1/auth/register", "/api/v1/auth/login", "/api/v1/auth/refresh"} {
		w = h.send(creq{method: http.MethodPost, path: path, client: "Web",
			body: map[string]any{"nickname": n3, "email": e3, "account": e3, "password": "secret123"}})
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", path, w.Body.String())
		assert.Equal(t, "VALIDATION_FAILED", errCode(t, w))
		requireNoCookie(t, w)
	}
	assert.Zero(t, h.countUsers("email = $1", e3), "a bad header creates nothing")
}

// TestFR_AC_1_CookieModeRefresh_Integration: an empty refresh_token (no body, {}, "") with the header and the cookie
// rotates the cookie and answers "" in the body; the old cookie is then refused and cleared. Without the header the
// request is refused and the cookie is not touched; with the header but no cookie it is refused.
func TestFR_AC_1_CookieModeRefresh_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	tok := requireSet(t, h.webLogin(email), maxAge)

	for name, body := range map[string]any{"no body": nil, "empty object": `{}`, "empty token": map[string]any{"refresh_token": ""}} {
		w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/refresh", client: "web", cookie: tok, body: body})
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", name, w.Body.String())
		next := requireSet(t, w, maxAge)
		require.NotEqual(t, tok, next, name)
		tp := decodeTo[tokenPair](t, w)
		assert.Equal(t, "", tp.RefreshToken, name)
		assert.NotEmpty(t, tp.AccessToken, name)
		assert.NotContains(t, w.Body.String(), next, name)
		assert.NotContains(t, w.Body.String(), tok, name)

		h.clk.Advance(refreshGrace + time.Millisecond) // within the grace time it would still pass (CI-O-014)
		old := h.cookieRefresh(tok)
		require.Equal(t, http.StatusUnauthorized, old.Code, "%s: the rotated cookie is spent", name)
		requireNoCookie(t, old) // a spent token keeps the cookie: it may be another tab's new one (CI-B-033 (4))
		tok = next
	}

	w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/refresh", cookie: tok, body: map[string]any{"refresh_token": ""}})
	require.Equal(t, http.StatusUnauthorized, w.Code, "cookie mode without the header")
	assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))
	requireNoCookie(t, w)
	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/refresh", client: "plugin", cookie: tok})
	require.Equal(t, http.StatusUnauthorized, w.Code, "plugin is body mode")
	requireNoCookie(t, w)
	require.Equal(t, http.StatusOK, h.cookieRefresh(tok).Code, "the refused requests did not spend the cookie")

	w = h.cookieRefresh("")
	require.Equal(t, http.StatusUnauthorized, w.Code, "the header without a cookie")
	assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))

	w = h.cookieRefresh("not-a-token")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	requireCleared(t, w)
}

// TestFR_AC_1_BodyWinsOverCookie_Integration: a request with a non-empty refresh_token in the body and a cookie uses
// the body only: the new token comes back in the body, no Set-Cookie, and the cookie's token is still valid; the same
// for logout (the body token is revoked, the cookie's is not).
func TestFR_AC_1_BodyWinsOverCookie_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	body := decodeTo[tokenPair](t, h.register(email, "", nick, "secret123"))
	ck := requireSet(t, h.webLogin(email), maxAge)

	w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/refresh", client: "web", cookie: ck,
		body: map[string]any{"refresh_token": body.RefreshToken}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireNoCookie(t, w)
	next := decodeTo[tokenPair](t, w)
	require.NotEmpty(t, next.RefreshToken, "a token from the body goes back in the body")
	// past the grace time (CI-O-014), a used token is refused; so the cookie's 200 below proves it was never used
	h.clk.Advance(refreshGrace + time.Millisecond)
	assert.Equal(t, http.StatusUnauthorized, h.refresh(body.RefreshToken).Code, "the body token was rotated")

	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: next.AccessToken, client: "web", cookie: ck,
		body: map[string]any{"refresh_token": next.RefreshToken}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireNoCookie(t, w)
	assert.Equal(t, http.StatusUnauthorized, h.refresh(next.RefreshToken).Code, "the body token is revoked")
	w = h.cookieRefresh(ck)
	require.Equal(t, http.StatusOK, w.Code, "the cookie's token was neither used nor revoked")
	requireSet(t, w, maxAge)
}

// TestFR_AC_1_CookieModeLogout_Integration: logout with the header and the cookie revokes the access token and the
// cookie's refresh token and clears the cookie.
func TestFR_AC_1_CookieModeLogout_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	w := h.webLogin(email)
	ck := requireSet(t, w, maxAge)
	access := decodeTo[tokenPair](t, w).AccessToken

	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web", cookie: ck})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"ok":true}`, w.Body.String())
	requireCleared(t, w)
	assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/me", access, nil).Code, "access revoked")
	w = h.cookieRefresh(ck)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "the cookie's refresh token is revoked")
	requireNoCookie(t, w) // spent: logout has cleared the cookie already
}

// TestFR_AC_1_LogoutWithoutRefreshToken_Integration (CI-B-033 (1), (3)): logout always revokes the access token and
// answers 200. Without X-YT-Client: web and with an empty refresh_token (no body, {}, ""): the cookie is neither read
// nor touched, so its refresh token stays valid. With the header but no cookie: the answer clears the cookie.
func TestFR_AC_1_LogoutWithoutRefreshToken_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)

	for name, body := range map[string]any{"no body": nil, "empty object": `{}`, "empty token": map[string]any{"refresh_token": ""}} {
		w := h.webLogin(email)
		ck := requireSet(t, w, maxAge)
		access := decodeTo[tokenPair](t, w).AccessToken

		w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, cookie: ck, body: body})
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", name, w.Body.String())
		assert.JSONEq(t, `{"ok":true}`, w.Body.String(), name)
		requireNoCookie(t, w)
		_, err := h.verifier.Verify(context.Background(), access)
		assert.Error(t, err, "%s: the access token is revoked", name)
		assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/me", access, nil).Code, name)
		w = h.cookieRefresh(ck)
		require.Equal(t, http.StatusOK, w.Code, "%s: the cookie was not read, its refresh token stays valid", name)
		requireSet(t, w, maxAge)
	}

	for name, body := range map[string]any{"no body": nil, "empty object": `{}`, "empty token": map[string]any{"refresh_token": ""}} {
		access := decodeTo[tokenPair](t, h.webLogin(email)).AccessToken
		w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web", body: body})
		require.Equal(t, http.StatusOK, w.Code, "%s, header without a cookie: %s", name, w.Body.String())
		assert.JSONEq(t, `{"ok":true}`, w.Body.String(), name)
		requireCleared(t, w)
		_, err := h.verifier.Verify(context.Background(), access)
		assert.Error(t, err, "%s: the access token is revoked", name)
		assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/me", access, nil).Code, "%s: access revoked", name)
	}
}

// TestFR_AC_1_CookieModeBanned_Integration: a banned user's cookie-mode refresh is 403 ACCOUNT_BANNED and clears the
// cookie.
func TestFR_AC_1_CookieModeBanned_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	w := h.webLogin(email)
	ck := requireSet(t, w, h.refreshMaxAge())
	_, err := h.pool.Exec(context.Background(), "UPDATE users SET status = 'banned' WHERE id = $1", decodeTo[tokenPair](t, w).User.ID)
	require.NoError(t, err)

	w = h.cookieRefresh(ck)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	requireCleared(t, w)
}

// TestFR_AC_1_CookieModeRedisDown_Integration: without Redis a cookie-mode refresh fails closed (503) and keeps the
// cookie, so the client can retry; a cookie-mode logout that cannot revoke (503) keeps it too, for the retry.
func TestFR_AC_1_CookieModeRedisDown_Integration(t *testing.T) {
	h := newHarness(t, opts{brokenRedis: true})
	email, _, nick := uniq()
	w := h.send(creq{method: http.MethodPost, path: "/api/v1/auth/register", client: "web",
		body: map[string]any{"nickname": nick, "email": email, "password": "secret123", "channel": "web"}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	ck := requireSet(t, w, h.refreshMaxAge())
	access := decodeTo[tokenPair](t, w).AccessToken

	w = h.cookieRefresh(ck)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	requireNoCookie(t, w)

	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web", cookie: ck})
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	requireNoCookie(t, w)

	// the header without a cookie (CI-B-033 (2)): the access token cannot be revoked → 503, no clearing header
	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web"})
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	requireNoCookie(t, w)
}

// TestFR_AC_1_CookieModeConcurrentRefresh_Integration: on a pool of 2 (AGENTS.md §8: 2 connections, 12 requests),
// first 12 cookie-mode refreshes with a fresh cookie: all rotate it, each to its own valid token, so whichever
// answer the browser applies last, it holds a working cookie (CI-O-014; until then one won and 11 were refused).
// Then 12 with a cookie a refresh used more than refreshGrace ago: all are refused and send no Set-Cookie, so the
// cookie another tab has just set survives (CI-B-033 (4)).
func TestFR_AC_1_CookieModeConcurrentRefresh_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	fresh := requireSet(t, h.webLogin(email), maxAge)
	for _, w := range concurrently(12, func() *httptest.ResponseRecorder { return h.cookieRefresh(fresh) }) {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, http.StatusOK, h.cookieRefresh(requireSet(t, w, maxAge)).Code, "each new cookie works")
	}

	ck := requireSet(t, h.webLogin(email), maxAge)
	require.Equal(t, http.StatusOK, h.cookieRefresh(ck).Code)
	h.clk.Advance(refreshGrace + time.Millisecond)

	for _, w := range concurrently(12, func() *httptest.ResponseRecorder { return h.cookieRefresh(ck) }) {
		require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
		requireNoCookie(t, w)
	}
}

// TestFR_AC_1_CookieTokenNeverLogged_Integration: the tokens that travel by cookie (issued at login, rotated by
// refresh, revoked by logout) appear in no log line and in no response body.
func TestFR_AC_1_CookieTokenNeverLogged_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	maxAge := h.refreshMaxAge()
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	w := h.webLogin(email)
	t1 := requireSet(t, w, maxAge)
	bodies := []string{w.Body.String()}
	w = h.cookieRefresh(t1)
	require.Equal(t, http.StatusOK, w.Code)
	t2 := requireSet(t, w, maxAge)
	access := decodeTo[tokenPair](t, w).AccessToken
	bodies = append(bodies, w.Body.String())
	w = h.cookieRefresh(t1) // spent: refused
	bodies = append(bodies, w.Body.String())
	w = h.send(creq{method: http.MethodPost, path: "/api/v1/auth/logout", bearer: access, client: "web", cookie: t2})
	require.Equal(t, http.StatusOK, w.Code)
	bodies = append(bodies, w.Body.String())

	logs := h.logs.String()
	require.Contains(t, logs, "/api/v1/auth/refresh", "the request lines were captured")
	for _, tok := range []string{t1, t2} {
		assert.NotContains(t, logs, tok)
		for _, b := range bodies {
			assert.NotContains(t, b, tok)
		}
	}
}

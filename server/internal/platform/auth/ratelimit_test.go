package auth_test

// NFR-SEC "接口限流", per-user part (CI-A-009 (2b)): a verifier built with auth.Limited makes every middleware that
// accepts its token admit the caller through the limiter, at most ratelimit.user_per_minute per user id in any minute;
// one more is 429 RATE_LIMITED with Retry-After, before the handler, the ban check or any database work. The Redis
// limiter itself, concurrency and the production wiring are covered in cmd/api (nfr_sec_user_limit_integration_test.go).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// countLimiter admits at most limit calls per action+subject (no window: the tests never wait) and records each call.
type countLimiter struct {
	mu    sync.Mutex
	n     map[string]int64
	calls []string // action:subject:limit:window
}

func (l *countLimiter) Allow(_ context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n == nil {
		l.n = map[string]int64{}
	}
	l.calls = append(l.calls, action+":"+subject+":"+window.String())
	k := action + ":" + subject
	if l.n[k] >= limit {
		return false, 1500 * time.Millisecond
	}
	l.n[k]++
	return true, 0
}

// fixedParams returns n for ratelimit.user_per_minute, or err.
type fixedParams struct {
	n   int64
	err error
}

func (p fixedParams) Int(_ context.Context, key string) (int64, error) {
	if key != auth.UserPerMinuteKey {
		return 0, errors.New("unexpected key " + key)
	}
	return p.n, p.err
}

// adminTokens accepts "admin:<ULID>" only.
type adminTokens struct{}

func (adminTokens) Verify(_ context.Context, tok string) (auth.Principal, error) {
	id, ok := strings.CutPrefix(tok, "admin:")
	if !ok || !ids.ValidULID(id) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	return auth.Principal{UserID: id, Kind: "human"}, nil
}

// countingAccounts is authtest.Accounts with a call counter.
type countingAccounts struct {
	authtest.Accounts
	mu    sync.Mutex
	calls int
}

func (a *countingAccounts) Status(ctx context.Context, id string) (string, error) {
	a.mu.Lock()
	a.calls++
	a.mu.Unlock()
	return a.Accounts.Status(ctx, id)
}

type limitFixture struct {
	lim      *countLimiter
	accounts *countingAccounts
	handled  map[string]int // route → handler runs
	e        *gin.Engine
}

// newLimitFixture mounts one route per middleware: /req (Required), /opt (Optional), /act (RequireActive), /adm
// (Admin), all through Gates whose verifiers carry the limit n.
func newLimitFixture(t *testing.T, p auth.IntParams) *limitFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := &limitFixture{lim: &countLimiter{}, accounts: &countingAccounts{}, handled: map[string]int{}}
	g := auth.Gates{
		User:     auth.Limited(authtest.Verifier{}, auth.ActionUser, f.lim, p),
		Admin:    auth.Limited(adminTokens{}, auth.ActionAdmin, f.lim, p),
		Accounts: f.accounts,
	}
	var mu sync.Mutex
	h := func(c *gin.Context) {
		mu.Lock()
		f.handled[c.FullPath()]++
		mu.Unlock()
		c.Status(http.StatusNoContent)
	}
	f.e = gin.New()
	f.e.GET("/req", g.Required(), h)
	f.e.GET("/opt", g.Optional(), h)
	f.e.POST("/act", g.Active(), h)
	f.e.GET("/adm", g.AdminOnly(), h)
	f.e.GET("/plain", auth.Required(g.User), h) // how module account mounts getMe and logout
	return f
}

func (f *limitFixture) do(method, path, authz string) (*httptest.ResponseRecorder, string) {
	r := httptest.NewRequest(method, path, nil)
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	f.e.ServeHTTP(w, r)
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w, body.Code
}

// TestNfrSec_UserLimit_EveryGate: on each middleware, a user's limit+1-th request is 429 RATE_LIMITED with a
// Retry-After rounded up to whole seconds, and its handler does not run; RequireActive refuses before the ban check.
func TestNfrSec_UserLimit_EveryGate(t *testing.T) {
	for _, tc := range []struct{ method, path, prefix string }{
		{http.MethodGet, "/req", ""}, {http.MethodGet, "/opt", ""}, {http.MethodPost, "/act", ""},
		{http.MethodGet, "/adm", "admin:"}, {http.MethodGet, "/plain", ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := newLimitFixture(t, fixedParams{n: 3})
			tok := "Bearer " + tc.prefix + ids.NewULID()
			for i := 0; i < 3; i++ {
				w, _ := f.do(tc.method, tc.path, tok)
				require.Equal(t, http.StatusNoContent, w.Code, "request %d", i)
			}
			statusReads := f.accounts.calls
			w, code := f.do(tc.method, tc.path, tok)
			require.Equal(t, http.StatusTooManyRequests, w.Code)
			require.Equal(t, "RATE_LIMITED", code)
			require.Equal(t, "2", w.Header().Get("Retry-After"), "1.5 s rounds up")
			require.Equal(t, 3, f.handled[tc.path], "the refused request reached no handler")
			require.Equal(t, statusReads, f.accounts.calls, "no ban check for a refused request")
			for _, call := range f.lim.calls {
				require.True(t, strings.HasSuffix(call, ":1m0s"), "window is one minute: %s", call)
			}
		})
	}
}

// TestNfrSec_UserLimit_PerUserBuckets: two users do not share a bucket, and user and admin tokens count apart (the
// limiter key is action + user id).
func TestNfrSec_UserLimit_PerUserBuckets(t *testing.T) {
	f := newLimitFixture(t, fixedParams{n: 2})
	a, b := ids.NewULID(), ids.NewULID()
	for i := 0; i < 2; i++ {
		w, _ := f.do(http.MethodGet, "/req", "Bearer "+a)
		require.Equal(t, http.StatusNoContent, w.Code)
	}
	w, _ := f.do(http.MethodGet, "/opt", "Bearer "+a) // the bucket is per user, not per route
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	w, _ = f.do(http.MethodGet, "/req", "Bearer "+b)
	require.Equal(t, http.StatusNoContent, w.Code, "another user is not affected")
	w, _ = f.do(http.MethodGet, "/adm", "Bearer admin:"+a)
	require.Equal(t, http.StatusNoContent, w.Code, "an admin token counts in its own bucket")
	require.Contains(t, f.lim.calls, auth.ActionUser+":"+a+":1m0s")
	require.Contains(t, f.lim.calls, auth.ActionAdmin+":"+a+":1m0s")
}

// TestNfrSec_UserLimit_OnlyAcceptedTokensCount: a guest (no header) and every rejected token (forged, not Bearer)
// never reach the limiter, so they cannot fill or spend a user's bucket; the edge zone yt_ip limits them by address
// (TestNfrGw_EveryRequestUnderIPZone). A user token on the admin gate is 403 and is not counted either.
func TestNfrSec_UserLimit_OnlyAcceptedTokensCount(t *testing.T) {
	f := newLimitFixture(t, fixedParams{n: 1})
	w, _ := f.do(http.MethodGet, "/opt", "")
	require.Equal(t, http.StatusNoContent, w.Code, "guest read")
	for _, h := range []string{"Bearer not-a-ulid", "Basic dXNlcjpwYXNz", "Bearer "} {
		w, code := f.do(http.MethodGet, "/req", h)
		require.Equal(t, http.StatusUnauthorized, w.Code, h)
		require.Equal(t, "UNAUTHENTICATED", code, h)
	}
	w, code := f.do(http.MethodGet, "/adm", "Bearer "+ids.NewULID())
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "FORBIDDEN", code)
	require.Empty(t, f.lim.calls)
}

// TestNfrSec_UserLimit_BadParameter: a parameter that cannot be read, or is below 1, is 500 and the handler does not
// run (a contract bug must not switch the limit off silently).
func TestNfrSec_UserLimit_BadParameter(t *testing.T) {
	for name, p := range map[string]fixedParams{"read error": {err: errors.New("db down")}, "zero": {n: 0}, "negative": {n: -5}} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, p)
			w, code := f.do(http.MethodPost, "/act", "Bearer "+ids.NewULID())
			require.Equal(t, http.StatusInternalServerError, w.Code)
			require.Equal(t, "INTERNAL", code)
			require.Zero(t, f.handled["/act"])
			require.Empty(t, f.lim.calls)
		})
	}
}

// TestNfrSec_UserLimit_PlainVerifierUnlimited: a verifier not built with Limited (module tests) is not limited.
func TestNfrSec_UserLimit_PlainVerifierUnlimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.GET("/", auth.Required(authtest.Verifier{}), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	tok := "Bearer " + ids.NewULID()
	for i := 0; i < 50; i++ {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", tok)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		require.Equal(t, http.StatusNoContent, w.Code)
	}
}

func TestNfrSec_UserLimit_LimitedPanicsOnNil(t *testing.T) {
	require.Panics(t, func() { auth.Limited(nil, auth.ActionUser, &countLimiter{}, fixedParams{n: 1}) })
	require.Panics(t, func() { auth.Limited(authtest.Verifier{}, auth.ActionUser, nil, fixedParams{n: 1}) })
	require.Panics(t, func() { auth.Limited(authtest.Verifier{}, auth.ActionUser, &countLimiter{}, nil) })
	require.Panics(t, func() { auth.Limited(authtest.Verifier{}, "", &countLimiter{}, fixedParams{n: 1}) })
}

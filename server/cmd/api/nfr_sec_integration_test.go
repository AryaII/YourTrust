//go:build integration

package main

// NFR-SEC (PRD 9 安全, architecture 11.1) on the production wiring: the per-address limit on register and login, the
// auth matrix of every mounted route, and no secret or user content in any log line.

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// postFrom sends an empty JSON object from addr. The body is invalid on purpose: the limit counts attempts, and a 400
// costs no password hash.
func postFrom(e http.Handler, path, addr string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = addr + ":5000"
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

// burst sends n parallel requests and counts the ones that were not 429; every 429 must be RATE_LIMITED with a
// Retry-After of 1..60 seconds.
func burst(t *testing.T, e http.Handler, path, addr string, n int) int {
	t.Helper()
	ws := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); ws[i] = postFrom(e, path, addr) }()
	}
	wg.Wait()
	passed := 0
	for _, w := range ws {
		if w.Code != http.StatusTooManyRequests {
			require.Less(t, w.Code, 500, w.Body.String())
			passed++
			continue
		}
		var eb errBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb))
		require.Equal(t, "RATE_LIMITED", eb.Code)
		ra := w.Header().Get("Retry-After")
		require.Regexp(t, `^([1-9]|[1-5][0-9]|60)$`, ra)
	}
	return passed
}

// param reads an integer config_params value as the server does (the seed of migrations 0002 and 0006).
func param(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	n, err := params.New(pool, clock.Real{}).Int(context.Background(), key)
	require.NoError(t, err)
	return n
}

// TestNfrSec_RegisterLoginIPLimit_Integration: with the real Redis, 50 parallel register calls from one address let
// exactly auth.ip_per_minute (10) through (PRD 13.3); login from that address has its own 10 (CI-B-011 (3)); another
// address is not affected; a minute later (fake clock) the address may try again.
func TestNfrSec_RegisterLoginIPLimit_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	addr := randomAddr()
	limit := int(param(t, pool, account.IPPerMinuteKey))
	require.Equal(t, limit, burst(t, e, "/api/v1/auth/register", addr, 50), "register")
	require.Equal(t, limit, burst(t, e, "/api/v1/auth/login", addr, 50), "login")
	require.NotEqual(t, http.StatusTooManyRequests, postFrom(e, "/api/v1/auth/login", randomAddr()).Code, "another address")
	clk.Advance(61 * time.Second)
	require.NotEqual(t, http.StatusTooManyRequests, postFrom(e, "/api/v1/auth/login", addr).Code, "a minute later")
}

// TestNfrSec_RegisterLoginIPLimitRedisDown_Integration: with Redis refusing connections the limit falls back to the
// in-process window at half the limit (architecture 11.3, "stricter on writes"): exactly 5 of 50 pass.
func TestNfrSec_RegisterLoginIPLimitRedisDown_Integration(t *testing.T) {
	pool := testenv.PG(t)
	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = broken.Close() })
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, broken, "nfrsec", clock.Real{})
	require.EqualValues(t, claim.FallbackLimit(param(t, pool, account.IPPerMinuteKey)), burst(t, e, "/api/v1/auth/login", randomAddr(), 50))
}

// The writes a banned account may still make: leaving, and the two ways to dispute the ban (CI-B-001, brief).
var bannedMayWrite = map[string]bool{"logout": true, "createAppeal": true, "contactModerators": true}

// TestNfrSec_AuthMatrix_Integration walks every mounted route of the production wiring with no token, a valid token of
// an active user and a valid token of a banned user (PRD 9 "越权测试"; brief acceptance "every in-scope operation tested
// for no token, valid token and banned user"):
//   - guest-callable operations never answer with an auth error;
//   - login-only operations answer 401 LOGIN_REQUIRED without a token and pass the gate with a valid one;
//   - writes answer 403 ACCOUNT_BANNED to a banned user (except bannedMayWrite); a login-only read may do so only if
//     its contract lists the code;
//   - admin operations answer 401 without a token and 403 FORBIDDEN to every user-audience token;
//   - every error body matches the contract's Error schema and a status the operation declares.
//
// The ids in the paths are random, so most valid-token calls end in 400 or 404; that is enough to show the gate let
// them through. No call may answer 500.
func TestNfrSec_AuthMatrix_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	ctx := context.Background()
	c := loadContract(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	bearer := func(id string) string {
		p, err := tok.Issue(id, "human", 0, time.Hour)
		require.NoError(t, err)
		return "Bearer " + p.Access
	}
	activeID := testenv.NewUser(t, pool, "human")
	bannedID := testenv.NewUser(t, pool, "human")
	_, err := pool.Exec(ctx, `UPDATE users SET status = 'banned', banned_reason = 'nfr-sec test' WHERE id = $1`, bannedID)
	require.NoError(t, err)

	authCodes := map[string]bool{"LOGIN_REQUIRED": true, "UNAUTHENTICATED": true, "ACCOUNT_BANNED": true}
	var counts [4]int // guest, login-only read, login-only write, admin
	for _, r := range mountedRoutes(t, e, c) {
		path := concretePath(r.Path)
		// fresh tokens for every route: logout revokes the token it is called with
		active, banned := bearer(activeID), bearer(bannedID)
		xe, _ := r.Op.Op.Extensions["x-errors"].([]any)
		check := func(who string, w *httptest.ResponseRecorder) {
			t.Helper()
			require.NotEqual(t, http.StatusInternalServerError, w.Code, "%s %s: %s", r, who, w.Body.String())
			if w.Code >= 400 {
				checkErrorBody(t, c, r, w)
			}
		}
		switch {
		case r.Op.Guest:
			counts[0]++
			for who, h := range map[string]string{"no token": "", "valid token": active, "banned user": banned} {
				w, eb := call(e, r.Method, path, h)
				check(who, w)
				if refreshCredential[r.Op.ID] {
					require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s %s: no refresh token in the body or cookie", r, who)
					continue
				}
				require.False(t, authCodes[eb.Code], "%s %s: guest-callable but answered %s", r, who, eb.Code)
				require.NotEqual(t, "RATE_LIMITED", eb.Code, "%s %s: the limiter answered, not the handler", r, who)
			}
		case r.Admin():
			counts[3]++
			w, _ := call(e, r.Method, path, "")
			check("no token", w)
			require.Equal(t, http.StatusUnauthorized, w.Code, "%s no token", r)
			for who, h := range map[string]string{"valid token": active, "banned user": banned} {
				w, eb := call(e, r.Method, path, h)
				check(who, w)
				require.Equal(t, http.StatusForbidden, w.Code, "%s %s", r, who)
				require.Equal(t, "FORBIDDEN", eb.Code, "%s %s: a user token on an admin route", r, who)
			}
		default:
			write := r.Method != http.MethodGet
			counts[map[bool]int{false: 1, true: 2}[write]]++
			w, eb := call(e, r.Method, path, "")
			check("no token", w)
			require.Equal(t, http.StatusUnauthorized, w.Code, "%s no token", r)
			require.Equal(t, "LOGIN_REQUIRED", eb.Code, "%s no token", r)

			w, eb = call(e, r.Method, path, active)
			check("valid token", w)
			require.False(t, authCodes[eb.Code], "%s: an active user was stopped by the gate (%s)", r, eb.Code)

			w, eb = call(e, r.Method, path, banned)
			check("banned user", w)
			require.NotEqual(t, http.StatusUnauthorized, w.Code, "%s banned user: the token is valid", r)
			switch {
			case write && !bannedMayWrite[r.Op.ID]:
				require.Equal(t, http.StatusForbidden, w.Code, "%s banned user", r)
				require.Equal(t, "ACCOUNT_BANNED", eb.Code, "%s banned user", r)
				require.Contains(t, xe, "ACCOUNT_BANNED", "%s: the contract lists ACCOUNT_BANNED", r)
			case eb.Code == "ACCOUNT_BANNED":
				require.Contains(t, xe, "ACCOUNT_BANNED", "%s: answered ACCOUNT_BANNED, which the contract does not list", r)
			}
		}
	}
	// No admin route is mounted before M7; the admin gate itself is checked on a probe route in TestAuthGates_Integration.
	// When the admin API is mounted, the admin branch above covers every route.
	for i, name := range []string{"guest-callable", "login-only read", "login-only write"} {
		require.Positive(t, counts[i], "no %s route mounted", name)
	}
	t.Logf("checked %d guest-callable, %d login-only read, %d login-only write and %d admin routes",
		counts[0], counts[1], counts[2], counts[3])
}

// TestNfrSec_NoSecretsInLogs_Integration drives register, login, a wrong password, refresh, getMe, createClaim,
// castVote, createComment, createEvidence, lookupClaims, bindClaimSource and logout through the production wiring
// with a debug-level logger, then checks (AGENTS.md §8, conventions §12): no password, access or refresh token, JWT
// key, page snippet, evidence or comment body or vote value appears in any log line, and no response carries the
// password or its hash.
func TestNfrSec_NoSecretsInLogs_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	var logs syncBuf
	log := logging.NewTo(&logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	httpx.Mount(e, wire(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{}, log))

	addr := randomAddr()
	mark := strings.ToLower(ids.NewULID()[16:]) // a unique marker inside every piece of user content
	var bodies []string
	do := func(method, path, bearer string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		r.RemoteAddr = addr + ":5000"
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		require.NotEqual(t, http.StatusInternalServerError, w.Code, "%s %s: %s", method, path, w.Body.String())
		bodies = append(bodies, w.Body.String())
		return w
	}
	type pair struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	decode := func(w *httptest.ResponseRecorder, v any) {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), v), w.Body.String())
	}

	pw := "Pw" + mark + "9"
	email := "nfrsec-" + mark + "@example.com"
	w := do(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"nickname": "sec" + mark[:8], "email": email, "password": pw, "channel": "web",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var reg pair
	decode(w, &reg)
	require.Equal(t, http.StatusUnauthorized, do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": email, "password": pw + "x"}).Code)
	w = do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": email, "password": pw})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var lg pair
	decode(w, &lg)
	w = do(http.MethodPost, "/api/v1/auth/refresh", "", map[string]any{"refresh_token": lg.RefreshToken})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var rf pair
	decode(w, &rf)
	require.Equal(t, http.StatusOK, do(http.MethodGet, "/api/v1/me", rf.AccessToken, nil).Code)

	other := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	w = do(http.MethodPost, "/api/v1/claims", rf.AccessToken, map[string]any{"title": "说法标题 " + mark + " 是否属实", "domain": "technology"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+other+"/votes", rf.AccessToken,
		map[string]any{"kind": "credibility", "value": "not_credible"}).Code)
	require.Equal(t, http.StatusCreated, do(http.MethodPost, "/api/v1/claims/"+other+"/comments", rf.AccessToken,
		map[string]any{"body": "评论正文 comment-" + mark}).Code)
	require.Equal(t, http.StatusCreated, do(http.MethodPost, "/api/v1/claims/"+other+"/evidences", rf.AccessToken,
		map[string]any{"stance": "refute", "body": "证据正文 evidence-" + mark, "source_url": "https://example.com/e/" + mark}).Code)
	pageURL := "https://example.com/page-" + mark
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/lookup", "",
		map[string]any{"url": pageURL, "domain_hash": "0123456789abcdef", "title": "标题 " + mark, "snippet": "页面摘要 snippet-" + mark}).Code)
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+other+"/sources", rf.AccessToken,
		map[string]any{"url": pageURL, "via": "manual"}).Code)
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/auth/logout", rf.AccessToken, map[string]any{"refresh_token": rf.RefreshToken}).Code)

	// error paths: the same calls on an engine whose Redis refuses connections (warnings, 503 on refresh) write to the
	// same log
	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = broken.Close() })
	down := httpx.NewEngine(log)
	httpx.Mount(down, wire(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, broken, n, clock.Real{}, log))
	healthy := e
	e = down
	require.Equal(t, http.StatusUnauthorized, do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": email, "password": pw + "x"}).Code)
	w = do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": email, "password": pw})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var dl pair
	decode(w, &dl)
	require.Equal(t, http.StatusServiceUnavailable, do(http.MethodPost, "/api/v1/auth/refresh", "", map[string]any{"refresh_token": dl.RefreshToken}).Code)
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/lookup", "",
		map[string]any{"url": pageURL, "domain_hash": "0123456789abcdef", "title": "标题 " + mark, "snippet": "页面摘要 snippet-" + mark}).Code)
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+other+"/votes", dl.AccessToken,
		map[string]any{"kind": "credibility", "value": "not_credible"}).Code)
	e = healthy

	out := logs.String()
	require.Contains(t, out, `"level":"warn"`, "control: the Redis outage was logged")
	lines := 0
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		lines++
		var rec map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec), "every log line is JSON: %s", sc.Text())
		for k := range rec {
			for _, bad := range []string{"password", "token", "snippet", "body", "secret", "authorization"} {
				assert.NotContains(t, strings.ToLower(k), bad, "log key %q in %s", k, sc.Text())
			}
		}
	}
	require.Positive(t, lines, "the access log wrote nothing")
	require.Contains(t, out, `"route":"/api/v1/claims/:claim_id/comments","method":"POST","status":201`,
		"control: the requests above are in the log")
	for name, secret := range map[string]string{
		"password": pw, "JWT key": testSecret,
		"access token": reg.AccessToken, "refresh token": reg.RefreshToken,
		"login access": lg.AccessToken, "login refresh": lg.RefreshToken,
		"access, Redis down": dl.AccessToken, "refresh, Redis down": dl.RefreshToken,
		"rotated access": rf.AccessToken, "rotated refresh": rf.RefreshToken,
		"comment body": "comment-" + mark, "evidence body": "evidence-" + mark, "page snippet": "snippet-" + mark,
		"vote value": "not_credible",
	} {
		assert.NotContains(t, out, secret, "%s in the logs", name)
	}
	for _, b := range bodies {
		assert.NotContains(t, b, pw)
		assert.NotContains(t, b, "argon2id")
		assert.NotContains(t, b, "password_hash")
	}
}

// syncBuf is a log sink for many request goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

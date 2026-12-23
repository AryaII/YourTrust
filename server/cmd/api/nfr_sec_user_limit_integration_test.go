//go:build integration

package main

// NFR-SEC "接口限流", per-user part (CI-A-009 (2b)) on the production wiring: every request that carries an accepted
// access token counts against ratelimit.user_per_minute (600, migration 0002) for its user id, on Redis through one
// Lua script; one more is 429 RATE_LIMITED with Retry-After. The number is read from config_params.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// getAs sends GET path with the bearer.
func getAs(e http.Handler, path, bearer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

// meBurst sends n parallel GET /api/v1/me as one user (module account mounts it with auth.Required(gates.User), not
// through the Gates methods) and returns how many were admitted. Every admitted one is 200; every refused one is 429
// RATE_LIMITED with a Retry-After of 1..60 seconds.
func meBurst(t *testing.T, e http.Handler, bearer string, n int) int {
	t.Helper()
	ws := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); ws[i] = getAs(e, "/api/v1/me", bearer) }()
	}
	wg.Wait()
	passed := 0
	for _, w := range ws {
		if w.Code != http.StatusTooManyRequests {
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			passed++
			continue
		}
		var eb errBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb))
		require.Equal(t, "RATE_LIMITED", eb.Code)
		require.NotEmpty(t, eb.RequestID)
		require.Regexp(t, `^([1-9]|[1-5][0-9]|60)$`, w.Header().Get("Retry-After"))
	}
	return passed
}

// TestNfrSec_UserLimit_Integration: with the real Redis, limit+40 parallel requests of one user let exactly
// ratelimit.user_per_minute through (the Lua script prunes, counts and records in one step, so no two requests take
// the last slot); another user has its own bucket; a minute later (fake clock) the user is admitted again.
func TestNfrSec_UserLimit_Integration(t *testing.T) {
	pool := limitPool(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	other := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	limit := int(param(t, pool, auth.UserPerMinuteKey))

	require.Equal(t, limit, meBurst(t, e, u, limit+40))
	require.Equal(t, http.StatusOK, getAs(e, "/api/v1/me", other).Code, "another user is not affected")
	require.Equal(t, http.StatusTooManyRequests, getAs(e, "/api/v1/wallet", u).Code, "the bucket is per user, not per route")

	clk.Advance(61 * time.Second)
	require.Equal(t, http.StatusOK, getAs(e, "/api/v1/me", u).Code, "a minute later")
}

// TestNfrSec_UserLimit_EveryAuthenticatedRoute_Integration walks every route the API mounts (wire, as serve does)
// with the token of a user whose bucket is full: every operation whose contract security accepts a bearer token
// answers 429 RATE_LIMITED in the standard error body before its handler, so a route added later is covered without
// editing this test. Operations open only to guests (register, login, refresh, the top-up callback) do not
// authenticate and are not refused for that user. Admin routes answer a user token with 403 and do not count it.
func TestNfrSec_UserLimit_EveryAuthenticatedRoute_Integration(t *testing.T) {
	pool := limitPool(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	c := loadContract(t)
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	limit := int(param(t, pool, auth.UserPerMinuteKey))
	require.Equal(t, limit, meBurst(t, e, u, limit+1))

	var limited, open int
	for _, r := range mountedRoutes(t, e, c) {
		w, eb := call(e, r.Method, concretePath(r.Path), "Bearer "+u)
		switch {
		case r.Admin():
			require.Equal(t, http.StatusForbidden, w.Code, "%s", r)
		case pendingOptional[r.Op.ID] != "":
			require.NotEqual(t, http.StatusTooManyRequests, w.Code,
				"%s is limited now: remove it from pendingOptional (%s)", r, pendingOptional[r.Op.ID])
		case acceptsBearer(c, r.Op):
			limited++
			if !assert.Equal(t, http.StatusTooManyRequests, w.Code, "%s", r) {
				continue // list every unlimited route, not only the first
			}
			require.Equal(t, "RATE_LIMITED", eb.Code, "%s", r)
			require.NotEmpty(t, w.Header().Get("Retry-After"), "%s", r)
			var v any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
			require.NoError(t, c.doc.Components.Schemas["Error"].Value.VisitJSON(v), "%s: Error schema", r)
		default:
			open++
			require.NotEqual(t, "RATE_LIMITED", eb.Code, "%s does not authenticate, so the user limit does not apply", r)
		}
	}
	require.Positive(t, limited)
	require.Positive(t, open)
	t.Logf("%d authenticated routes refused, %d guest-only routes not limited", limited, open)
}

// pendingOptional are operations whose contract accepts a token but whose module mounts no auth middleware, so the
// per-user limit cannot see the caller. Each entry names its contract issue; the test fails once the route is
// limited, so the entry goes away with the fix.
var pendingOptional = map[string]string{
	"searchClaims": "CI-A-014 (1): module claim mounts GET /claims without g.Optional()",
}

// acceptsBearer reports whether the operation's security (or the global one) lists a non-empty requirement.
func acceptsBearer(c *contract, op contractOp) bool {
	sec := c.doc.Security
	if op.Op.Security != nil {
		sec = *op.Op.Security
	}
	for _, req := range sec {
		if len(req) > 0 {
			return true
		}
	}
	return false
}

// TestNfrSec_UserLimitRedisDown_Integration: with Redis refusing connections the limit falls back to the in-process
// window at half the limit (architecture 11.3 "限流退到进程内；写接口偏严"; each API instance then counts on its own),
// and the requests themselves are still served from PostgreSQL.
func TestNfrSec_UserLimitRedisDown_Integration(t *testing.T) {
	pool := limitPool(t)
	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = broken.Close() })
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, broken, "nfrsec", clk)
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	limit := param(t, pool, auth.UserPerMinuteKey)

	require.EqualValues(t, claim.FallbackLimit(limit), meBurst(t, e, u, int(limit)))
}

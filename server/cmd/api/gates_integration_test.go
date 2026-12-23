//go:build integration

package main

// The shared auth gates (CI-044, CI-B-001) on the production wiring: newGates with PostgreSQL (account status) and
// Redis (revocation list), tokens from the real issuer (account.Tokens). Each middleware sits on a probe route here,
// because no module mounts Optional, RequireActive or Admin yet.

import (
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
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// probeEngine mounts the three gates the way a module would: GET /api/v1/probe (Optional), POST /api/v1/probe
// (RequireActive; the handler writes nothing but runs a transaction, as a real write does) and GET
// /admin/api/v1/probe (Admin). Each answers 200 with the caller's id, or "guest".
func probeEngine(g auth.Gates, pool *pgxpool.Pool) *gin.Engine {
	e := httpx.NewEngine(logging.NewTo(io.Discard, "api-server", "error"))
	who := func(c *gin.Context) {
		if p, ok := auth.FromContext(c.Request.Context()); ok {
			c.String(http.StatusOK, p.UserID)
			return
		}
		c.String(http.StatusOK, "guest")
	}
	e.GET("/api/v1/probe", g.Optional(), who)
	e.POST("/api/v1/probe", g.Active(), func(c *gin.Context) {
		err := db.InTx(c.Request.Context(), pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(c.Request.Context(), `SELECT pg_sleep(0.02)`)
			return err
		})
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		who(c)
	})
	e.GET("/admin/api/v1/probe", g.AdminOnly(), who)
	return e
}

func probe(e http.Handler, method, path, authz string) (int, string) {
	r := httptest.NewRequest(method, path, nil)
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		return w.Code, w.Body.String()
	}
	var eb errBody
	_ = json.Unmarshal(w.Body.Bytes(), &eb)
	return w.Code, eb.Code
}

// adminToken signs an aud=admin access token the way the M7 admin login will (same key, same claims).
func adminToken(t *testing.T, userID string, exp time.Time) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: "human", RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{"admin"}, ID: ids.NewULID(), ExpiresAt: jwt.NewNumericDate(exp),
	}}).SignedString([]byte(testSecret))
	require.NoError(t, err)
	return s
}

func TestAuthGates_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	ctx := context.Background()
	clk := clock.Real{}
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	g := newGates(cfg, pool, rdb, n, clk, logging.NewTo(io.Discard, "api-server", "error"), &claim.Limiter{Redis: rdb, NS: n, Clock: clk})
	e := probeEngine(g, pool)

	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	user := testenv.NewUser(t, pool, "human")
	banned := testenv.NewUser(t, pool, "human")
	_, err := pool.Exec(ctx, `UPDATE users SET status = 'banned', banned_reason = 'test' WHERE id = $1`, banned)
	require.NoError(t, err)

	valid, err := tok.Issue(user, "human", 0, time.Hour)
	require.NoError(t, err)
	bannedPair, err := tok.Issue(banned, "human", 0, time.Hour)
	require.NoError(t, err)
	ghostPair, err := tok.Issue(ids.NewULID(), "human", 0, time.Hour) // well-formed, no account
	require.NoError(t, err)
	old := &account.Tokens{Secret: []byte(testSecret), Clock: clock.NewFake(clk.Now().Add(-time.Hour))}
	expired, err := old.Issue(user, "human", 0, time.Hour) // access exp = 45 minutes ago
	require.NoError(t, err)
	forger := &account.Tokens{Secret: []byte(testSecret + "-other"), Clock: clk}
	forged, err := forger.Issue(user, "human", 0, time.Hour)
	require.NoError(t, err)
	admin := adminToken(t, user, clk.Now().Add(15*time.Minute))
	adminExpired := adminToken(t, user, clk.Now().Add(-time.Second))

	bad := map[string]string{
		"expired":           "Bearer " + expired.Access,
		"forged":            "Bearer " + forged.Access,
		"refresh as access": "Bearer " + valid.Refresh,
	}
	var revokedAccess, revokedAdmin string
	if rdb != nil {
		rev := &account.Revocations{Redis: rdb, NS: n}
		p, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		info, err := tok.ParseAccess(p.Access)
		require.NoError(t, err)
		require.NoError(t, rev.Revoke(ctx, info.JTI, clk.Now(), info.Exp))
		revokedAccess = p.Access
		bad["revoked"] = "Bearer " + revokedAccess

		revokedAdmin = adminToken(t, user, clk.Now().Add(15*time.Minute))
		var cl auth.Claims
		_, _, err = jwt.NewParser().ParseUnverified(revokedAdmin, &cl)
		require.NoError(t, err)
		require.NoError(t, rev.Revoke(ctx, cl.ID, clk.Now(), cl.ExpiresAt.Time))
	}

	// Its own subtest, so a run without Redis shows SKIP instead of a silent pass.
	t.Run("revoked", func(t *testing.T) {
		if rdb == nil {
			t.Skip("YT_TEST_REDIS_ADDR not set: the revocation list cannot be checked")
		}
		for _, c := range []struct{ method, path, authz string }{
			{http.MethodGet, "/api/v1/probe", "Bearer " + revokedAccess},
			{http.MethodPost, "/api/v1/probe", "Bearer " + revokedAccess},
			{http.MethodGet, "/admin/api/v1/probe", "Bearer " + revokedAccess},
			{http.MethodGet, "/admin/api/v1/probe", "Bearer " + revokedAdmin},
		} {
			code, body := probe(e, c.method, c.path, c.authz)
			require.Equal(t, http.StatusUnauthorized, code, "%s %s", c.method, c.path)
			require.Equal(t, "UNAUTHENTICATED", body, "%s %s", c.method, c.path)
		}
	})

	t.Run("optional", func(t *testing.T) {
		code, body := probe(e, http.MethodGet, "/api/v1/probe", "")
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "guest", body, "no token → guest")
		code, body = probe(e, http.MethodGet, "/api/v1/probe", "Bearer "+valid.Access)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, user, body, "valid token → caller")
		for name, h := range bad {
			code, body := probe(e, http.MethodGet, "/api/v1/probe", h)
			require.Equal(t, http.StatusUnauthorized, code, name)
			require.Equal(t, "UNAUTHENTICATED", body, "%s: never a silent guest", name)
		}
	})

	t.Run("require_active", func(t *testing.T) {
		code, body := probe(e, http.MethodPost, "/api/v1/probe", "")
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "LOGIN_REQUIRED", body)
		code, body = probe(e, http.MethodPost, "/api/v1/probe", "Bearer "+valid.Access)
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, user, body)
		code, body = probe(e, http.MethodPost, "/api/v1/probe", "Bearer "+bannedPair.Access)
		require.Equal(t, http.StatusForbidden, code)
		require.Equal(t, "ACCOUNT_BANNED", body, "banned, read from the database")
		code, body = probe(e, http.MethodPost, "/api/v1/probe", "Bearer "+ghostPair.Access)
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "UNAUTHENTICATED", body, "token of an account that does not exist")
		for name, h := range bad {
			code, body := probe(e, http.MethodPost, "/api/v1/probe", h)
			require.Equal(t, http.StatusUnauthorized, code, name)
			require.Equal(t, "UNAUTHENTICATED", body, name)
		}
		// a ban takes effect on the next request, while the access token is still valid
		_, err := pool.Exec(ctx, `UPDATE users SET status = 'banned', banned_reason = 'test' WHERE id = $1`, user)
		require.NoError(t, err)
		code, body = probe(e, http.MethodPost, "/api/v1/probe", "Bearer "+valid.Access)
		require.Equal(t, http.StatusForbidden, code)
		require.Equal(t, "ACCOUNT_BANNED", body)
		code, _ = probe(e, http.MethodGet, "/api/v1/probe", "Bearer "+valid.Access)
		require.Equal(t, http.StatusOK, code, "reads behind Optional do not check bans")
		_, err = pool.Exec(ctx, `UPDATE users SET status = 'normal', banned_reason = NULL WHERE id = $1`, user)
		require.NoError(t, err)
	})

	t.Run("admin", func(t *testing.T) {
		code, body := probe(e, http.MethodGet, "/admin/api/v1/probe", "")
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "UNAUTHENTICATED", body, "admin route, no token")
		code, body = probe(e, http.MethodGet, "/admin/api/v1/probe", "Bearer "+admin)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, user, body)
		code, body = probe(e, http.MethodGet, "/admin/api/v1/probe", "Bearer "+valid.Access)
		require.Equal(t, http.StatusForbidden, code)
		require.Equal(t, "FORBIDDEN", body, "logged-in non-admin")
		adminBad := map[string]string{"expired admin token": "Bearer " + adminExpired}
		for k, v := range bad {
			adminBad[k] = v
		}
		if revokedAdmin != "" {
			adminBad["revoked admin token"] = "Bearer " + revokedAdmin
		}
		for name, h := range adminBad {
			code, body := probe(e, http.MethodGet, "/admin/api/v1/probe", h)
			require.Equal(t, http.StatusUnauthorized, code, name)
			require.Equal(t, "UNAUTHENTICATED", body, name)
		}
		// an admin token is not a user token
		code, body = probe(e, http.MethodGet, "/api/v1/probe", "Bearer "+admin)
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "UNAUTHENTICATED", body)
	})
}

// TestAuthGates_RequireActiveSmallPool_Integration: the status read happens in the middleware, before the handler's
// transaction, so 12 concurrent writes on a pool of 2 connections all finish (AGENTS.md §8: never a second pool
// connection while a transaction is open).
func TestAuthGates_RequireActiveSmallPool_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pcfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	clk := clock.Real{}
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	e := probeEngine(newGates(cfg, pool, nil, "", clk, logging.NewTo(io.Discard, "api-server", "error"), &claim.Limiter{Clock: clk}), pool)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}

	type res struct {
		code int
		body string
	}
	const n = 12
	out := make([]res, n)
	tokens := make([]string, n)
	for i := range tokens {
		p, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
		require.NoError(t, err)
		tokens[i] = "Bearer " + p.Access
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				c, b := probe(e, http.MethodPost, "/api/v1/probe", tokens[i])
				out[i] = res{c, b}
			}(i)
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("deadlock: 12 writes on a pool of 2 did not finish")
	}
	for i, r := range out {
		require.Equal(t, http.StatusOK, r.code, "request %d: %s", i, r.body)
	}
}

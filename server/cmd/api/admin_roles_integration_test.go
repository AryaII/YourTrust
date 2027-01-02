//go:build integration

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// grantedRoles is a RoleSource whose answer the test sets before each request.
type grantedRoles struct{ roles []auth.Role }

func (g *grantedRoles) Roles(context.Context, string) ([]auth.Role, error) { return g.roles, nil }

// adminAccessToken signs a valid aud=admin access token for userID, as the admin sign-in does (CI-A-035).
func adminAccessToken(t *testing.T, userID string, now time.Time) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: "human", RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{"admin"}, ID: ids.NewULID(),
		ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
	}}).SignedString([]byte(testSecret))
	require.NoError(t, err)
	return s
}

// contractRoles is the x-roles of op in api/openapi.yaml, or every role when it has none (adminMe).
func contractRoles(t *testing.T, c *contract, op string) []auth.Role {
	t.Helper()
	co, ok := c.ids[op]
	require.True(t, ok, "%s is not in the contract", op)
	raw, ok := co.Op.Extensions["x-roles"]
	if !ok {
		return auth.AllRoles
	}
	var out []auth.Role
	for _, v := range raw.([]any) {
		out = append(out, auth.Role(v.(string)))
	}
	return out
}

// roleViolations calls one admin route with a valid admin token under three grants and returns what is wrong: no
// role → must be 403 FORBIDDEN; every role outside the operation's x-roles → 403 FORBIDDEN; each single role of its
// x-roles → neither 401 nor 403 (the gate let it through; what the handler answers then is not this test's).
func roleViolations(t *testing.T, e http.Handler, src *grantedRoles, method, path string, allowed []auth.Role, tok func() string) []string {
	t.Helper()
	var out []string
	want403 := func(name string, roles []auth.Role) {
		src.roles = roles
		w, eb := call(e, method, path, "Bearer "+tok())
		if w.Code != http.StatusForbidden || eb.Code != "FORBIDDEN" {
			out = append(out, fmt.Sprintf("%s: got %d %s, want 403 FORBIDDEN", name, w.Code, eb.Code))
		}
	}
	want403("no role", nil)
	var others []auth.Role
	for _, r := range auth.AllRoles {
		if !auth.HasRole(allowed, r) {
			others = append(others, r)
		}
	}
	if len(others) > 0 {
		want403(fmt.Sprintf("roles %v outside x-roles", others), others)
	}
	for _, r := range allowed {
		src.roles = []auth.Role{r}
		w, eb := call(e, method, path, "Bearer "+tok())
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			out = append(out, fmt.Sprintf("role %s of x-roles: got %d %s, want the gate to let it through", r, w.Code, eb.Code))
		}
	}
	return out
}

// TestNfrSec_AdminRoutesNeedTheirRoles_Integration walks the real engine (real pool, so the per-user limit that
// AdminOp applies before the roles can read its parameter): every mounted route of the admin API refuses an admin
// token without a role and with only the roles outside its x-roles, and lets each role of its x-roles through. So a
// route mounted with the bare token gate (AdminOnly) or with another operation's id fails. The subtest "the walk
// discriminates" proves that on probe routes. The real engine mounts adminMe and adminLogout (module adminauth) today;
// the walk fails if it checks none.
func TestNfrSec_AdminRoutesNeedTheirRoles_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	c := loadContract(t)
	clk := clock.Real{}
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	src := &grantedRoles{}
	prev := adminRoleSource
	adminRoleSource = src
	t.Cleanup(func() { adminRoleSource = prev })
	user := testenv.NewUser(t, pool, "human") // a real account: adminMe reads its nickname
	// one token per call: adminLogout revokes the token it is given
	tok := func() string { return adminAccessToken(t, user, clk.Now()) }

	t.Run("the walk discriminates", func(t *testing.T) {
		g := newGates(cfg, pool, rdb, n, clk, logging.NewTo(io.Discard, "api-server", "error"),
			&claim.Limiter{Redis: rdb, NS: n, Clock: clk})
		const path = "/admin/api/v1/ledger/reconcile"
		allowed := contractRoles(t, c, "adminReconcile")
		for name, tc := range map[string]struct {
			mw     gin.HandlerFunc
			caught bool
		}{
			"AdminOp with its own id":      {g.AdminOp("adminReconcile"), false},
			"bare token gate (AdminOnly)":  {g.AdminOnly(), true},
			"AdminOp with another op's id": {g.AdminOp("adminMe"), true},
		} {
			e := httpx.NewEngine(logging.NewTo(io.Discard, "api-server", "error"))
			e.GET(path, tc.mw, func(c *gin.Context) { c.Status(http.StatusNoContent) })
			got := roleViolations(t, e, src, http.MethodGet, path, allowed, tok)
			require.Equal(t, tc.caught, len(got) > 0, "%s: %v", name, got)
		}
	})

	e := newEngine(cfg, pool, rdb, n, clk)
	var checked int
	for _, r := range mountedRoutes(t, e, c) {
		if !r.Admin() || r.Op.Guest {
			continue
		}
		checked++
		require.Empty(t, roleViolations(t, e, src, r.Method, concretePath(r.Path), contractRoles(t, c, r.Op.ID), tok), "%s", r)
	}
	t.Logf("%d mounted admin routes checked", checked)
	require.GreaterOrEqual(t, checked, 2, "adminMe and adminLogout at least")
}

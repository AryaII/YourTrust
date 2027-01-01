package main

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// adminAccessToken signs a valid aud=admin access token for a random account, as the admin sign-in will (CI-A-035).
func adminAccessToken(t *testing.T, now time.Time) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: "human", RegisteredClaims: jwt.RegisteredClaims{
		Subject: ids.NewULID(), Audience: jwt.ClaimStrings{"admin"}, ID: ids.NewULID(),
		ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
	}}).SignedString([]byte(testSecret))
	require.NoError(t, err)
	return s
}

// TestNfrSec_AdminRoutesNeedARole walks the real engine: every mounted route of the admin API answers 403 FORBIDDEN to
// a valid admin token whose account holds no role. cmd/api runs with auth.NoAdminRoles until the roles table exists,
// so a route mounted with the bare token gate (AdminOnly) instead of gates.AdminOp fails here. No token (401) and a
// user token (403) on the same routes are TestFR_AC_8_E14_GuestWritesNeedLogin's.
func TestNfrSec_AdminRoutesNeedARole(t *testing.T) {
	c := loadContract(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}

	g := newGates(cfg, nil, nil, ns.NS(""), clk, logging.NewTo(io.Discard, "api-server", "error"), &claim.Limiter{Clock: clk})
	require.Equal(t, auth.NoAdminRoles{}, g.Roles, "no account can hold an admin role before the roles table (CI-A-035)")

	e := newEngine(cfg, nil, nil, ns.NS(""), clk)
	tok := adminAccessToken(t, clk.Now())
	var n int
	for _, r := range mountedRoutes(t, e, c) {
		if !r.Admin() || r.Op.Guest {
			continue
		}
		n++
		w, eb := call(e, r.Method, concretePath(r.Path), "Bearer "+tok)
		require.Equal(t, http.StatusForbidden, w.Code, "%s: an admin token without a role", r)
		require.Equal(t, "FORBIDDEN", eb.Code, "%s: an admin token without a role", r)
		checkErrorBody(t, c, r, w)
	}
	t.Logf("%d mounted admin routes checked", n)
}

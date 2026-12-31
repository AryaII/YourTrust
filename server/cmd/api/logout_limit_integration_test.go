//go:build integration

package main

// CI-O-012 (1): logout is not under the per-user request limit (ratelimit.user_per_minute), on the production wiring.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// postJSON posts body to path with the given Authorization header ("" = none).
func postJSON(e http.Handler, path, authz, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = randomAddr() + ":5000"
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

// TestNfrSec_LogoutNotLimited_Integration: a user whose bucket is full gets 429 on getMe but can still log out (200);
// the access token and the refresh token are then revoked (getMe 401, refresh 401). The other checks stay: logout with
// a forged token is still 401.
func TestNfrSec_LogoutNotLimited_Integration(t *testing.T) {
	pool := limitPool(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	p, err := (&account.Tokens{Secret: []byte(testSecret), Clock: clk}).Issue(testenv.NewUser(t, pool, "human"), "human",
		time.Hour, 24*time.Hour)
	require.NoError(t, err)
	limit := int(param(t, pool, auth.UserPerMinuteKey))
	require.Equal(t, limit, meBurst(t, e, p.Access, limit+1))
	require.Equal(t, http.StatusTooManyRequests, getAs(e, "/api/v1/me", p.Access).Code, "the bucket is full")

	require.Equal(t, http.StatusUnauthorized,
		postJSON(e, "/api/v1/auth/logout", "Bearer "+p.Access+"x", `{"refresh_token":"`+p.Refresh+`"}`).Code,
		"a forged token is still refused")
	w := postJSON(e, "/api/v1/auth/logout", "Bearer "+p.Access, `{"refresh_token":"`+p.Refresh+`"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Equal(t, http.StatusUnauthorized, getAs(e, "/api/v1/me", p.Access).Code, "the access token is revoked")
	require.Equal(t, http.StatusUnauthorized,
		postJSON(e, "/api/v1/auth/refresh", "", `{"refresh_token":"`+p.Refresh+`"}`).Code, "the refresh token is revoked")
}

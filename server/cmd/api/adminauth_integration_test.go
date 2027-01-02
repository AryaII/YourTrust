//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// totpNow computes the current 6-digit code of secret (RFC 6238, HMAC-SHA1, 30 s), as an authenticator app does;
// written out here on purpose, apart from adminauth's own implementation.
func totpNow(secret []byte, now time.Time) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(now.Unix()/30))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1_000_000)
}

func postAdminJSON(e http.Handler, path string, body any) (int, map[string]any, string) {
	return postJSONFrom(e, path, body, randomAddr())
}

// TestNfrSec_AdminSignInWired_Integration: the API as serve wires it (real users table through the cmd/api adapter,
// module account's argon2id hasher and login lock, admin_roles as the role source): `api admin-create` makes a new
// account a superadmin and prints the otpauth link once; the two steps sign in; adminMe answers with the roles; a
// wrong password five times locks the admin sign-in with 429 LOGIN_LOCKED while the user login of the same account
// is counted apart; a plain user with a correct password is refused like a wrong password.
func TestNfrSec_AdminSignInWired_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	clk := clock.Real{}
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	key, _, err := cfg.AdminTOTPKeyBytes()
	require.NoError(t, err)

	suffix := strings.ToLower(ids.NewULID()[16:])
	email := "boss" + suffix + "@t.local"
	var out bytes.Buffer
	require.NoError(t, createAdmin(context.Background(), pool, testSecret, key, adminCreateInput{
		email: email, nickname: "boss_" + suffix[:6], roles: []auth.Role{auth.RoleSuperadmin},
		password: strings.NewReader("Passw0rd-boss\n"), // gitleaks:allow
	}, &out))
	m := regexp.MustCompile(`otpauth://\S+`).FindString(out.String())
	require.NotEmpty(t, m, out.String())
	u, err := url.Parse(m)
	require.NoError(t, err)
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	require.NoError(t, err)

	var again bytes.Buffer
	err = createAdmin(context.Background(), pool, testSecret, key, adminCreateInput{
		email: email, roles: []auth.Role{auth.RoleOps}, password: strings.NewReader(""),
	}, &again)
	require.Error(t, err, "an admin already")
	require.Empty(t, again.String())

	e := newEngine(cfg, pool, rdb, n, clk)
	code, body, raw := postAdminJSON(e, "/admin/api/v1/auth/login", map[string]any{"account": strings.ToUpper(email), "password": "Passw0rd-boss"}) // gitleaks:allow
	require.Equal(t, http.StatusOK, code, raw)
	code, body, raw = postAdminJSON(e, "/admin/api/v1/auth/verify-2fa", map[string]any{
		"challenge_id": body["challenge_id"], "code": totpNow(secret, clk.Now()), "trust_device": true})
	require.Equal(t, http.StatusOK, code, raw)
	access := body["access_token"].(string)
	admin := body["admin"].(map[string]any)
	require.Equal(t, []any{"superadmin"}, admin["roles"])

	req := httptest.NewRequest(http.MethodGet, "/admin/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"audit"`)

	// the user API does not take the admin token
	req = httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	w = httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	// a plain user with the right password: the same 401 as a wrong password
	plainEmail := "plain" + suffix + "@t.local"
	code, _, raw = postAdminJSON(e, "/api/v1/auth/register", map[string]any{"nickname": "pl_" + suffix[:6], "email": plainEmail,
		"password": "Passw0rd-plain", "channel": "web"}) // gitleaks:allow
	require.Equal(t, http.StatusCreated, code, raw)
	code, body, _ = postAdminJSON(e, "/admin/api/v1/auth/login", map[string]any{"account": plainEmail, "password": "Passw0rd-plain"}) // gitleaks:allow
	require.Equal(t, http.StatusUnauthorized, code)
	require.Equal(t, "INVALID_CREDENTIALS", body["code"])

	// five wrong passwords lock the admin sign-in (auth.login_fail_limit = 5); the user login is counted apart
	for i := 0; i < 5; i++ {
		code, body, _ = postJSONFrom(e, "/admin/api/v1/auth/login", map[string]any{"account": email, "password": "wrong-pass1"}, "10.9.8.7") // gitleaks:allow
	}
	require.Equal(t, http.StatusTooManyRequests, code)
	require.Equal(t, "LOGIN_LOCKED", body["code"])
	code, _, _ = postJSONFrom(e, "/admin/api/v1/auth/login", map[string]any{"account": email, "password": "Passw0rd-boss"}, "10.9.8.7") // gitleaks:allow
	require.Equal(t, http.StatusTooManyRequests, code)
	code, _, raw = postJSONFrom(e, "/api/v1/auth/login", map[string]any{"account": email, "password": "Passw0rd-boss"}, "10.9.8.7") // gitleaks:allow
	require.Equal(t, http.StatusOK, code, "the user login of the same account is not locked by admin failures: "+raw)
}

func postJSONFrom(e http.Handler, path string, body any, ip string) (int, map[string]any, string) {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m, w.Body.String()
}

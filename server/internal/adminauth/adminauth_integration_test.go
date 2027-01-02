//go:build integration

package adminauth_test

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/adminauth"
	"github.com/AryaII/yourtrust/server/internal/adminauth/adminauthdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

var (
	jwtSecret = []byte("adminauth-integration-test-secret-0123456789") // gitleaks:allow
	totpKey   = bytes.Repeat([]byte{0x5a}, 32)
)

// ── fakes for what cmd/api adapts from module account ──

// accounts is an in-memory Accounts; the users rows exist (testenv.NewUser) for the foreign keys.
type accounts struct {
	mu sync.Mutex
	m  map[string]adminauth.Account // by id
	l  map[string]string            // login → id
}

func (a *accounts) add(acct adminauth.Account, login string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.m[acct.ID], a.l[login] = acct, acct.ID
}

func (a *accounts) setStatus(id, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x := a.m[id]
	x.Status = status
	a.m[id] = x
}

func (a *accounts) ByLogin(_ context.Context, login string) (adminauth.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id, ok := a.l[login]
	if !ok {
		return adminauth.Account{}, adminauth.ErrNoAccount
	}
	return a.m[id], nil
}

func (a *accounts) ByID(_ context.Context, id string) (adminauth.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.m[id]
	if !ok {
		return adminauth.Account{}, adminauth.ErrNoAccount
	}
	return x, nil
}

// passwords: the stored hash of password p is "pw:"+p.
type passwords struct{}

func (passwords) Verify(_ context.Context, password, encoded string) (bool, error) {
	return encoded != "" && encoded == "pw:"+password, nil
}

// guard counts attempts per subject when they start and locks at limit.
type guard struct {
	mu    sync.Mutex
	n     map[string]int
	limit int
}

func (g *guard) Begin(_ context.Context, subject, _ string) (adminauth.Attempt, time.Duration, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n[subject] >= g.limit {
		return nil, time.Minute, true, nil
	}
	g.n[subject]++
	return subject, 0, false, nil
}

func (g *guard) Failed(_ context.Context, a adminauth.Attempt) (time.Duration, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n[a.(string)] >= g.limit {
		return time.Minute, true
	}
	return 0, false
}

func (g *guard) Succeeded(_ context.Context, a adminauth.Attempt) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.n, a.(string))
}

// ── harness ──

func (g *guard) setLimit(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.limit = n
}

// limiter is an auth.RateLimiter that admits the first allow requests of each action and subject.
type limiter struct {
	mu    sync.Mutex
	n     map[string]int64
	allow int64 // 0: no limit
}

func (l *limiter) Allow(_ context.Context, action, subject string, _ int64, _ time.Duration) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.allow == 0 {
		return true, 0
	}
	l.n[action+"|"+subject]++
	return l.n[action+"|"+subject] <= l.allow, 30 * time.Second
}

// intParams answers every key with 1 (the per-user limit parameter of auth.Limited).
type intParams struct{}

func (intParams) Int(context.Context, string) (int64, error) { return 1, nil }

// refuseAll is an auth.RateLimiter whose bucket is always full.
type refuseAll struct{}

func (refuseAll) Allow(context.Context, string, string, int64, time.Duration) (bool, time.Duration) {
	return false, time.Minute
}

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	e     *gin.Engine
	clk   *clock.Fake
	accts *accounts
	guard *guard
	ip    *limiter
	rdb   *goredis.Client
	ns    ns.NS
}

type harnessOpt func(*adminauth.Deps)

// fullBuckets puts every admin token route behind a per-user limit that always refuses (auth.Limited), while
// adminLogout keeps the bare verifier, as cmd/api wires it.
func fullBuckets(d *adminauth.Deps) {
	d.LogoutVerifier = d.Gates.Admin
	d.Gates.Admin = auth.Limited(d.Gates.Admin, auth.ActionAdmin, refuseAll{}, intParams{})
}

func newHarness(t *testing.T, maxConns int32, opts ...harnessOpt) *harness {
	t.Helper()
	_ = testenv.PG(t) // skip without YT_TEST_PG_DSN; migrate once
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set: the sign-in needs Redis")
	}
	// a clock near real time, because Redis keys expire in real time; whole 30-second steps ahead of the last run
	clk := clock.NewFake(time.Now().UTC().Truncate(30 * time.Second).Add(time.Second))
	h := &harness{t: t, pool: pool, clk: clk, accts: &accounts{m: map[string]adminauth.Account{}, l: map[string]string{}},
		guard: &guard{n: map[string]int{}, limit: 5}, ip: &limiter{n: map[string]int64{}}, rdb: rdb, ns: n}
	gates := auth.Gates{
		User:  &auth.JWT{Secret: jwtSecret, Redis: rdb, NS: n, Now: clk.Now},
		Admin: &auth.JWT{Secret: jwtSecret, Audience: "admin", Redis: rdb, NS: n, Now: clk.Now},
		Roles: adminauth.RoleReader{Q: adminauthdb.New(pool)},
	}
	d := adminauth.Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: gates, JWTSecret: jwtSecret, TOTPKey: totpKey,
		Accounts: h.accts, Passwords: passwords{}, Guard: h.guard, IPLimit: h.ip,
	}
	for _, o := range opts {
		o(&d)
	}
	gin.SetMode(gin.TestMode)
	h.e = gin.New()
	httpx.Mount(h.e, []httpx.Module{adminauth.Module(d)})
	return h
}

// admin is one admin account of a test: its login, password and TOTP secret.
type admin struct {
	id, login, password string
	secret              []byte
}

// newAdmin creates a user row and makes it an admin with roles through CreateAdmin (what `api admin-create` runs).
func (h *harness) newAdmin(roles ...auth.Role) admin {
	h.t.Helper()
	id := testenv.NewUser(h.t, h.pool, "human")
	a := admin{id: id, login: strings.ToLower("adm" + id[len(id)-10:] + "@t.local"), password: "Passw0rd-" + id[20:]} // gitleaks:allow
	acct := adminauth.Account{ID: id, Nickname: "adm_" + id[len(id)-8:], Kind: "human", Status: "normal", PasswordHash: "pw:" + a.password}
	h.accts.add(acct, a.login)
	if len(roles) == 0 {
		return a
	}
	uri, err := adminauth.CreateAdmin(context.Background(), h.pool, totpKey, adminauth.Grant{Account: acct, Login: a.login, Roles: roles})
	require.NoError(h.t, err)
	u, err := url.Parse(uri)
	require.NoError(h.t, err)
	a.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	require.NoError(h.t, err)
	return a
}

// code is the TOTP code of a at the harness clock plus d steps.
func (a admin) code(now time.Time, d int64) string { return adminauth.CodeAt(a.secret, now, d) }

type resp struct {
	code    int
	body    map[string]any
	raw     string
	cookies []*http.Cookie
	header  http.Header
}

func (r resp) str(k string) string { s, _ := r.body[k].(string); return s }

func (r resp) cookie(name string) *http.Cookie {
	for _, c := range r.cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

type reqOpt func(*http.Request)

func web(r *http.Request) { r.Header.Set("X-YT-Client", "web") }

func bearer(tok string) reqOpt {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
}

func withCookie(c *http.Cookie) reqOpt { return func(r *http.Request) { r.AddCookie(c) } }

func (h *harness) do(method, path string, body any, opts ...reqOpt) resp {
	h.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(h.t, err)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "/admin/api/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	for _, o := range opts {
		o(req)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	res := w.Result()
	defer res.Body.Close()
	out := resp{code: w.Code, raw: w.Body.String(), cookies: res.Cookies(), header: res.Header}
	_ = json.Unmarshal(w.Body.Bytes(), &out.body)
	return out
}

func (h *harness) login(a admin, device string, opts ...reqOpt) resp {
	body := map[string]any{"account": a.login, "password": a.password}
	if device != "" {
		body["device_token"] = device
	}
	return h.do(http.MethodPost, "/auth/login", body, opts...)
}

func (h *harness) verify(challenge, code string, trust bool, opts ...reqOpt) resp {
	return h.do(http.MethodPost, "/auth/verify-2fa", map[string]any{"challenge_id": challenge, "code": code, "trust_device": trust}, opts...)
}

// signIn runs both steps in body mode and enrols the device; it returns the step-2 answer.
func (h *harness) signIn(a admin, d int64) resp {
	h.t.Helper()
	l := h.login(a, "")
	require.Equal(h.t, http.StatusOK, l.code, l.raw)
	v := h.verify(l.str("challenge_id"), a.code(h.clk.Now(), d), true)
	require.Equal(h.t, http.StatusOK, v.code, v.raw)
	return v
}

func (h *harness) auditCount(action, targetType, targetID string) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_logs WHERE action = $1 AND target_type = $2 AND target_id = $3`,
		action, targetType, targetID).Scan(&n))
	return n
}

func (h *harness) liveDevices(userID string) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM admin_devices WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2`,
		userID, h.clk.Now()).Scan(&n))
	return n
}

func errCode(r resp) string { return r.str("code") }

// ── tests ──

// TestNfrSec_AdminSignInBodyMode walks the two steps in body mode (CI-A-035 (2)): password → challenge; a correct code
// on an untrusted device without trust_device → 403 UNTRUSTED_DEVICE (no token, the code not used up); with it → the
// pair, a device token, two audit lines; adminMe; the next sign-in on the enrolled device is trusted and needs no
// trust_device; a code is accepted once.
func TestNfrSec_AdminSignInBodyMode(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleFinance, auth.RoleOps)

	l := h.login(a, "")
	require.Equal(t, http.StatusOK, l.code, l.raw)
	require.Equal(t, false, l.body["device_trusted"])
	ch := l.str("challenge_id")
	require.NotEmpty(t, ch)
	require.Nil(t, l.body["access_token"], "no token at step 1")

	code := a.code(h.clk.Now(), 0)
	u := h.verify(ch, code, false)
	require.Equal(t, http.StatusForbidden, u.code, u.raw)
	require.Equal(t, "UNTRUSTED_DEVICE", errCode(u))
	require.Nil(t, u.body["access_token"])

	v := h.verify(ch, code, true)
	require.Equal(t, http.StatusOK, v.code, v.raw)
	require.NotEmpty(t, v.str("access_token"))
	require.NotEmpty(t, v.str("refresh_token"))
	require.EqualValues(t, 900, v.body["expires_in"])
	device := v.str("device_token")
	require.NotEmpty(t, device)
	adm := v.body["admin"].(map[string]any)
	require.Equal(t, a.id, adm["id"])
	require.ElementsMatch(t, []any{"finance", "ops"}, adm["roles"])
	require.Equal(t, 1, h.auditCount("adminVerify2fa", "user", a.id), "the sign-in is audited")
	require.Equal(t, 1, h.liveDevices(a.id))
	var devID string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT id FROM admin_devices WHERE user_id = $1`, a.id).Scan(&devID))
	require.Equal(t, 1, h.auditCount("adminVerify2fa", "admin_device", devID), "the enrolment is audited")
	var detail string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT detail::text FROM audit_logs WHERE target_id = $1 AND target_type = 'user' AND action = 'adminVerify2fa'`, a.id).Scan(&detail))
	require.NotContains(t, detail, code, "no code in the audit line")
	require.NotContains(t, detail, device, "no device token in the audit line")

	me := h.do(http.MethodGet, "/me", nil, bearer(v.str("access_token")))
	require.Equal(t, http.StatusOK, me.code, me.raw)
	require.ElementsMatch(t, []any{"finance", "ops"}, me.body["roles"])
	require.Contains(t, me.body["menus"], "ledger")
	require.Contains(t, me.body["menus"], "config")
	require.NotContains(t, me.body["menus"], "audit")
	require.Contains(t, me.body["permissions"], "adminAdjust")
	require.NotContains(t, me.body["permissions"], "adminAuditLogs")

	// the same code on a new challenge: used once already
	l2 := h.login(a, device)
	require.Equal(t, http.StatusOK, l2.code, l2.raw)
	require.Equal(t, true, l2.body["device_trusted"])
	r := h.verify(l2.str("challenge_id"), code, false)
	require.Equal(t, http.StatusUnauthorized, r.code, r.raw)
	require.Equal(t, "INVALID_CREDENTIALS", errCode(r))

	// the next step on the trusted device: no trust_device needed, no new device
	h.clk.Advance(30 * time.Second)
	v2 := h.verify(l2.str("challenge_id"), a.code(h.clk.Now(), 0), false)
	require.Equal(t, http.StatusOK, v2.code, v2.raw)
	require.Empty(t, v2.str("device_token"))
	require.Equal(t, 1, h.liveDevices(a.id))
	require.Equal(t, 2, h.auditCount("adminVerify2fa", "user", a.id))

	// the challenge ended with the sign-in
	r = h.verify(l2.str("challenge_id"), a.code(h.clk.Now(), 1), false)
	require.Equal(t, http.StatusUnauthorized, r.code)
	require.Equal(t, "UNAUTHENTICATED", errCode(r))
}

// TestNfrSec_AdminLoginRefusals: step 1 answers the same 401 INVALID_CREDENTIALS for an unknown account, a wrong
// password, a user who is not an admin (correct password) and an AI account; a banned admin is told only after a
// correct password (403 ACCOUNT_BANNED); failures lock the account (429 LOGIN_LOCKED with Retry-After); an unknown
// X-YT-Client is 400.
func TestNfrSec_AdminLoginRefusals(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleModerator)
	plain := h.newAdmin() // a user, no role

	msgs := map[string]bool{}
	for name, r := range map[string]resp{
		"unknown":        h.login(admin{login: "nobody@t.local", password: "x1234567"}, ""), // gitleaks:allow
		"wrong password": h.login(admin{login: a.login, password: "wrong-pass1"}, ""),       // gitleaks:allow
		"not an admin":   h.login(plain, ""),
	} {
		require.Equal(t, http.StatusUnauthorized, r.code, name)
		require.Equal(t, "INVALID_CREDENTIALS", errCode(r), name)
		msgs[r.str("message")] = true
	}
	require.Len(t, msgs, 1, "one answer: no account enumeration")

	aiID := testenv.NewUser(t, h.pool, "ai")
	h.accts.add(adminauth.Account{ID: aiID, Nickname: "ai", Kind: "ai", Status: "normal", PasswordHash: "pw:Passw0rd1"}, "ai@t.local") // gitleaks:allow
	_, err := h.pool.Exec(context.Background(), `INSERT INTO admin_roles (user_id, role) VALUES ($1, 'ops')`, aiID)
	require.NoError(t, err)
	r := h.login(admin{login: "ai@t.local", password: "Passw0rd1"}, "") // gitleaks:allow
	require.Equal(t, http.StatusUnauthorized, r.code, "an AI account never signs in to the back office")

	h.accts.setStatus(a.id, auth.StatusBanned)
	r = h.login(admin{login: a.login, password: "wrong-pass2"}, "") // gitleaks:allow
	require.Equal(t, "INVALID_CREDENTIALS", errCode(r), "a banned account is not revealed to a wrong password")
	r = h.login(a, "")
	require.Equal(t, http.StatusForbidden, r.code)
	require.Equal(t, "ACCOUNT_BANNED", errCode(r))

	b := h.newAdmin(auth.RoleOps)
	for i := 0; i < 4; i++ {
		r = h.login(admin{login: b.login, password: "wrong-pass3"}, "") // gitleaks:allow
		require.Equal(t, http.StatusUnauthorized, r.code, i)
	}
	r = h.login(admin{login: b.login, password: "wrong-pass3"}, "") // gitleaks:allow
	require.Equal(t, http.StatusTooManyRequests, r.code, "the 5th failure locks")
	require.Equal(t, "LOGIN_LOCKED", errCode(r))
	require.Equal(t, "60", r.header.Get("Retry-After"))
	r = h.login(b, "")
	require.Equal(t, http.StatusTooManyRequests, r.code, "locked: the right password waits too")
	require.NotEmpty(t, r.header.Get("Retry-After"))

	r = h.login(a, "", func(r *http.Request) { r.Header.Set("X-YT-Client", "plugin") })
	require.Equal(t, http.StatusBadRequest, r.code)
	r = h.do(http.MethodPost, "/auth/login", map[string]any{"account": "", "password": ""})
	require.Equal(t, http.StatusBadRequest, r.code)
	require.Equal(t, "VALIDATION_FAILED", errCode(r))
}

// TestNfrSec_AdminSignInPerAddressLimit: adminLogin and adminVerify2fa are limited per client address
// (auth.ip_per_minute, counted apart), before any password hash or code check: 429 RATE_LIMITED with Retry-After.
func TestNfrSec_AdminSignInPerAddressLimit(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleOps)
	h.ip.mu.Lock()
	h.ip.allow = 2
	h.ip.mu.Unlock()
	var ch string
	for i := 0; i < 2; i++ {
		l := h.login(a, "")
		require.Equal(t, http.StatusOK, l.code, l.raw)
		ch = l.str("challenge_id")
	}
	r := h.login(a, "")
	require.Equal(t, http.StatusTooManyRequests, r.code)
	require.Equal(t, "RATE_LIMITED", errCode(r))
	require.Equal(t, "30", r.header.Get("Retry-After"))
	for i := 0; i < 2; i++ {
		require.Equal(t, http.StatusUnauthorized, h.verify(ch, "000000", true).code, "verify is counted apart from login")
	}
	r = h.verify(ch, a.code(h.clk.Now(), 0), true)
	require.Equal(t, http.StatusTooManyRequests, r.code, "the right code waits too: no check past the limit")
	require.Equal(t, "RATE_LIMITED", errCode(r))
}

// TestNfrSec_AdminWrongCodesLockTheAdmin: wrong codes count against the admin across challenges (the login lock with
// its own subject), so a fresh challenge per five guesses buys nothing: the limit-th wrong code answers 429
// LOGIN_LOCKED with Retry-After, and later codes, the right one included, are not checked while locked.
func TestNfrSec_AdminWrongCodesLockTheAdmin(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleFinance)
	good := a.code(h.clk.Now(), 0)
	wrong := "000000"
	if good == wrong {
		wrong = "111111"
	}
	for i := 0; i < 4; i++ { // 2 on each of two challenges
		l := h.login(a, "")
		require.Equal(t, http.StatusOK, l.code, l.raw)
		r := h.verify(l.str("challenge_id"), wrong, true)
		require.Equal(t, "INVALID_CREDENTIALS", errCode(r), i)
	}
	l := h.login(a, "")
	r := h.verify(l.str("challenge_id"), wrong, true)
	require.Equal(t, http.StatusTooManyRequests, r.code, "the 5th wrong code of the admin, on a fresh challenge")
	require.Equal(t, "LOGIN_LOCKED", errCode(r))
	require.NotEmpty(t, r.header.Get("Retry-After"))
	l = h.login(a, "")
	r = h.verify(l.str("challenge_id"), good, true)
	require.Equal(t, http.StatusTooManyRequests, r.code, "locked: the right code is not checked")
	require.Equal(t, 0, h.auditCount("adminVerify2fa", "user", a.id))
}

// TestNfrSec_AdminLogoutWithFullBucket: adminLogout takes the admin token without the per-user limit (as logout,
// CI-O-012 (1)): an admin whose bucket is full gets 429 on adminMe but can still log out, and the token is revoked.
func TestNfrSec_AdminLogoutWithFullBucket(t *testing.T) {
	h := newHarness(t, 10, fullBuckets)
	a := h.newAdmin(auth.RoleOps)
	v := h.signIn(a, 0)
	at := v.str("access_token")
	me := h.do(http.MethodGet, "/me", nil, bearer(at))
	require.Equal(t, http.StatusTooManyRequests, me.code, "the bucket is full")
	out := h.do(http.MethodPost, "/auth/logout", map[string]any{"refresh_token": v.str("refresh_token")}, bearer(at))
	require.Equal(t, http.StatusOK, out.code, out.raw)
	r := h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": v.str("refresh_token")})
	require.Equal(t, http.StatusUnauthorized, r.code, "logout revoked the refresh token")
}

// TestNfrSec_AdminChallengeEnds: five wrong codes end the challenge (the correct code then gets 401 UNAUTHENTICATED);
// an unknown challenge and a malformed code are refused; a revoked role between the steps ends the sign-in.
func TestNfrSec_AdminChallengeEnds(t *testing.T) {
	h := newHarness(t, 10)
	h.guard.setLimit(100) // the challenge's own limit, not the admin's lock (TestNfrSec_AdminWrongCodesLockTheAdmin)
	a := h.newAdmin(auth.RoleSuperadmin)
	l := h.login(a, "")
	ch := l.str("challenge_id")
	good := a.code(h.clk.Now(), 0)
	wrong := "000000"
	if good == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		r := h.verify(ch, wrong, true)
		require.Equal(t, http.StatusUnauthorized, r.code, i)
		require.Equal(t, "INVALID_CREDENTIALS", errCode(r), i)
	}
	gone, err := h.rdb.Exists(context.Background(), h.ns.RedisKey("adminauth", "challenge", ch)).Result()
	require.NoError(t, err)
	require.Zero(t, gone, "the 5th wrong code itself ended the challenge")
	r := h.verify(ch, good, true)
	require.Equal(t, http.StatusUnauthorized, r.code)
	require.Equal(t, "UNAUTHENTICATED", errCode(r), "ended after 5 wrong codes")
	require.Equal(t, 0, h.auditCount("adminVerify2fa", "user", a.id), "a failure is not audited")

	r = h.verify("no-such-challenge", good, true)
	require.Equal(t, "UNAUTHENTICATED", errCode(r))
	r = h.verify(ch, "12ab56", true)
	require.Equal(t, http.StatusBadRequest, r.code)

	l = h.login(a, "")
	_, err = h.pool.Exec(context.Background(), `DELETE FROM admin_roles WHERE user_id = $1`, a.id)
	require.NoError(t, err)
	r = h.verify(l.str("challenge_id"), good, true)
	require.Equal(t, http.StatusUnauthorized, r.code, "no role left since step 1")
	require.Equal(t, 0, h.liveDevices(a.id))
}

// TestNfrSec_AdminOneCodeOneSignIn_Concurrent: 12 challenges of one admin verified at the same moment with the same
// correct code on a pool of 2 connections: exactly one sign-in, the 11 others 401 INVALID_CREDENTIALS, no deadlock,
// one device, one audit line (AGENTS.md §8: pool of 2, 12 concurrent requests).
func TestNfrSec_AdminOneCodeOneSignIn_Concurrent(t *testing.T) {
	h := newHarness(t, 2)
	h.guard.setLimit(100) // the 11 used-up codes must reach the check, not the admin's lock
	a := h.newAdmin(auth.RoleFinance)
	chs := make([]string, 12)
	for i := range chs {
		l := h.login(a, "")
		require.Equal(t, http.StatusOK, l.code, l.raw)
		chs[i] = l.str("challenge_id")
	}
	code := a.code(h.clk.Now(), 0)
	codes := make([]string, len(chs))
	var wg sync.WaitGroup
	for i := range chs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := h.verify(chs[i], code, true)
			codes[i] = strconv.Itoa(r.code) + " " + errCode(r)
		}(i)
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, c := range codes {
		switch c {
		case "200 ":
			ok++
		case "401 INVALID_CREDENTIALS": // the code was used by the winner
			refused++
		}
	}
	require.Equal(t, 1, ok, "%v", codes)
	require.Equal(t, 11, refused, "%v", codes)
	require.Equal(t, 1, h.liveDevices(a.id))
	require.Equal(t, 1, h.auditCount("adminVerify2fa", "user", a.id))
}

// TestNfrSec_AdminDeviceLimit: at most 5 live trusted devices; enrolling a sixth revokes the oldest live one
// (CI-O-017 (2)), and the revoked device is untrusted at the next sign-in.
func TestNfrSec_AdminDeviceLimit(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleOps)
	var devices []string
	for i := 0; i < 6; i++ {
		v := h.signIn(a, 0)
		devices = append(devices, v.str("device_token"))
		h.clk.Advance(30 * time.Second)
	}
	require.Equal(t, 5, h.liveDevices(a.id))
	l := h.login(a, devices[0])
	require.Equal(t, false, l.body["device_trusted"], "the oldest was revoked")
	l = h.login(a, devices[1])
	require.Equal(t, true, l.body["device_trusted"])
	l = h.login(a, devices[5])
	require.Equal(t, true, l.body["device_trusted"])

	other := h.newAdmin(auth.RoleOps)
	l = h.login(other, devices[5])
	require.Equal(t, false, l.body["device_trusted"], "a device token is one admin's")

	h.clk.Advance(31 * 24 * time.Hour) // past auth.admin_trusted_device_days (30)
	l = h.login(a, devices[5])
	require.Equal(t, false, l.body["device_trusted"], "expired")
}

// TestNfrSec_AdminRefresh: rotation in body mode; the new refresh token keeps the sign-in's expiry (never extended);
// the old one is accepted again within 10 s (grace) and refused later; after the 8 hours 401; an account that lost
// its roles gets 403 FORBIDDEN, a banned one 403 ACCOUNT_BANNED, and the token is revoked.
func TestNfrSec_AdminRefresh(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleFinance)
	v := h.signIn(a, 0)
	rt := v.str("refresh_token")
	signedAt := h.clk.Now()

	h.clk.Advance(time.Hour)
	r := h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": rt})
	require.Equal(t, http.StatusOK, r.code, r.raw)
	rt2 := r.str("refresh_token")
	require.NotEqual(t, rt, rt2)
	require.Empty(t, r.str("device_token"))
	require.Equal(t, signedAt.Add(8*time.Hour).Unix(), expOf(t, rt2), "never extended past the sign-in's 8 hours")

	h.clk.Advance(5 * time.Second)
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": rt})
	require.Equal(t, http.StatusOK, r.code, "within the 10-second grace")
	h.clk.Advance(6 * time.Second)
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": rt})
	require.Equal(t, http.StatusUnauthorized, r.code, "spent")

	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": v.str("access_token")})
	require.Equal(t, http.StatusUnauthorized, r.code, "an access token is not a refresh token")
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""})
	require.Equal(t, http.StatusUnauthorized, r.code, "cookie mode needs the header")

	h.clk.Set(signedAt.Add(8*time.Hour - time.Minute))
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": rt2})
	require.Equal(t, http.StatusOK, r.code, r.raw)
	require.EqualValues(t, 60, r.body["expires_in"], "the access token ends with the shift, not 15 minutes later")
	require.Equal(t, signedAt.Add(8*time.Hour).Unix(), expOf(t, r.str("access_token")))
	rt3 := r.str("refresh_token")

	h.clk.Set(signedAt.Add(8*time.Hour + time.Second))
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": rt3})
	require.Equal(t, http.StatusUnauthorized, r.code, "the shift is over: sign in with a code again")

	h.clk.Set(signedAt.Add(time.Hour + 2*time.Minute))
	b := h.newAdmin(auth.RoleOps)
	vb := h.signIn(b, 0)
	_, err := h.pool.Exec(context.Background(), `DELETE FROM admin_roles WHERE user_id = $1`, b.id)
	require.NoError(t, err)
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": vb.str("refresh_token")})
	require.Equal(t, http.StatusForbidden, r.code)
	require.Equal(t, "FORBIDDEN", errCode(r))
	_, err = h.pool.Exec(context.Background(), `INSERT INTO admin_roles (user_id, role) VALUES ($1, 'ops')`, b.id)
	require.NoError(t, err)
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": vb.str("refresh_token")})
	require.Equal(t, http.StatusUnauthorized, r.code, "the refused token was revoked")

	h.clk.Advance(30 * time.Second)
	vb = h.signIn(b, 0)
	h.accts.setStatus(b.id, auth.StatusBanned)
	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": vb.str("refresh_token")})
	require.Equal(t, http.StatusForbidden, r.code)
	require.Equal(t, "ACCOUNT_BANNED", errCode(r))
}

func expOf(t *testing.T, tok string) int64 {
	t.Helper()
	parts := strings.Split(tok, ".")
	require.Len(t, parts, 3)
	raw, err := base64URL(parts[1])
	require.NoError(t, err)
	var cl struct {
		Exp int64 `json:"exp"`
	}
	require.NoError(t, json.Unmarshal(raw, &cl))
	return cl.Exp
}

// TestNfrSec_AdminCookieMode: with X-YT-Client: web the refresh token and the device token travel in HttpOnly,
// Secure, SameSite=Strict cookies on /admin/api/v1/auth and the body carries ""; the device cookie makes the next
// sign-in trusted; refresh reads and rotates yt_admin_rt; logout revokes both tokens, clears yt_admin_rt and keeps
// yt_admin_device.
func TestNfrSec_AdminCookieMode(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleSuperadmin)
	l := h.login(a, "", web)
	v := h.verify(l.str("challenge_id"), a.code(h.clk.Now(), 0), true, web)
	require.Equal(t, http.StatusOK, v.code, v.raw)
	require.Empty(t, v.str("refresh_token"))
	require.Empty(t, v.str("device_token"))
	rt, dev := v.cookie(adminauth.RefreshCookie), v.cookie(adminauth.DeviceCookie)
	require.NotNil(t, rt)
	require.NotNil(t, dev)
	for _, c := range []*http.Cookie{rt, dev} {
		require.True(t, c.HttpOnly && c.Secure, c.Name)
		require.Equal(t, http.SameSiteStrictMode, c.SameSite, c.Name)
		require.Equal(t, "/admin/api/v1/auth", c.Path, c.Name)
		require.NotContains(t, v.raw, c.Value, "a cookie token never reaches the body")
	}
	require.Equal(t, 8*3600, rt.MaxAge)
	require.Equal(t, 30*24*3600, dev.MaxAge)

	h.clk.Advance(30 * time.Second)
	l = h.login(a, "", web, withCookie(dev))
	require.Equal(t, true, l.body["device_trusted"])
	l = h.login(a, "", withCookie(dev))
	require.Equal(t, false, l.body["device_trusted"], "body mode reads the body, not the cookie")
	l = h.login(a, "not-this-one", web, withCookie(dev))
	require.Equal(t, true, l.body["device_trusted"], "cookie mode reads the cookie, not the body")

	r := h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""}, web, withCookie(rt))
	require.Equal(t, http.StatusOK, r.code, r.raw)
	require.Empty(t, r.str("refresh_token"))
	rt2 := r.cookie(adminauth.RefreshCookie)
	require.NotNil(t, rt2)
	require.NotEqual(t, rt.Value, rt2.Value)
	require.Less(t, rt2.MaxAge, 8*3600, "the rotated cookie ends with the sign-in's token")

	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""}, web)
	require.Equal(t, http.StatusUnauthorized, r.code, "no cookie")

	out := h.do(http.MethodPost, "/auth/logout", nil, web, withCookie(rt2), bearer(v.str("access_token")))
	require.Equal(t, http.StatusOK, out.code, out.raw)
	cleared := out.cookie(adminauth.RefreshCookie)
	require.NotNil(t, cleared)
	require.Less(t, cleared.MaxAge, 0)
	require.Nil(t, out.cookie(adminauth.DeviceCookie), "the trusted device stays trusted")

	r = h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""}, web, withCookie(rt2))
	require.Equal(t, http.StatusUnauthorized, r.code, "logout revoked the refresh token")
	me := h.do(http.MethodGet, "/me", nil, bearer(v.str("access_token")))
	require.Equal(t, http.StatusUnauthorized, me.code, "logout revoked the access token")

	// a refused refresh (no role left, or banned) clears the cookie
	for _, refuse := range []func(id string){
		func(id string) {
			_, err := h.pool.Exec(context.Background(), `DELETE FROM admin_roles WHERE user_id = $1`, id)
			require.NoError(t, err)
		},
		func(id string) { h.accts.setStatus(id, auth.StatusBanned) },
	} {
		b := h.newAdmin(auth.RoleOps)
		l := h.login(b, "", web)
		v := h.verify(l.str("challenge_id"), b.code(h.clk.Now(), 0), true, web)
		require.Equal(t, http.StatusOK, v.code, v.raw)
		refuse(b.id)
		r := h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""}, web, withCookie(v.cookie(adminauth.RefreshCookie)))
		require.Equal(t, http.StatusForbidden, r.code, r.raw)
		c := r.cookie(adminauth.RefreshCookie)
		require.NotNil(t, c, "the refused cookie is cleared")
		require.Less(t, c.MaxAge, 0)
	}
}

// TestNfrSec_AdminMeAndLogoutGate: adminMe and adminLogout stand behind AdminOp: no token 401, a user token 403, an
// admin token whose account has no role left 403; logout in body mode revokes the refresh token in the body.
func TestNfrSec_AdminMeAndLogoutGate(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleModerator)
	v := h.signIn(a, 0)
	at := v.str("access_token")

	require.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/me", nil).code)
	userTok := userToken(t, a.id, h.clk.Now())
	require.Equal(t, http.StatusForbidden, h.do(http.MethodGet, "/me", nil, bearer(userTok)).code, "a user token")
	require.Equal(t, http.StatusForbidden, h.do(http.MethodPost, "/auth/logout", nil, bearer(userTok)).code)

	me := h.do(http.MethodGet, "/me", nil, bearer(at))
	require.Equal(t, http.StatusOK, me.code)
	require.Equal(t, []any{"moderator"}, me.body["roles"])
	require.NotContains(t, me.body["menus"], "ledger")
	require.Contains(t, me.body["menus"], "tickets")

	out := h.do(http.MethodPost, "/auth/logout", map[string]any{"refresh_token": v.str("refresh_token")}, bearer(at))
	require.Equal(t, http.StatusOK, out.code, out.raw)
	require.Empty(t, out.cookies, "body mode touches no cookie")
	r := h.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": v.str("refresh_token")})
	require.Equal(t, http.StatusUnauthorized, r.code)

	h.clk.Advance(30 * time.Second)
	v = h.signIn(a, 0)
	_, err := h.pool.Exec(context.Background(), `DELETE FROM admin_roles WHERE user_id = $1`, a.id)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, h.do(http.MethodGet, "/me", nil, bearer(v.str("access_token"))).code,
		"roles are read on every request, never from the token")
}

// TestNfrSec_AdminCreate: admin-create grants the roles and the second factor in one transaction with its audit line,
// refuses an account that is an admin already, an AI account and an unknown role; the TOTP secret is stored sealed.
func TestNfrSec_AdminCreate(t *testing.T) {
	h := newHarness(t, 10)
	a := h.newAdmin(auth.RoleSuperadmin, auth.RoleSuperadmin)
	var roles []string
	rows, err := h.pool.Query(context.Background(), `SELECT role FROM admin_roles WHERE user_id = $1 AND granted_by IS NULL`, a.id)
	require.NoError(t, err)
	for rows.Next() {
		var r string
		require.NoError(t, rows.Scan(&r))
		roles = append(roles, r)
	}
	require.Equal(t, []string{"superadmin"}, roles)
	var sealed []byte
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT secret_enc FROM admin_second_factors WHERE user_id = $1`, a.id).Scan(&sealed))
	require.Len(t, sealed, 49)
	require.False(t, bytes.Contains(sealed, a.secret), "sealed, not plain")
	require.Equal(t, 1, h.auditCount("admin_create", "user", a.id))

	acct, _ := h.accts.ByID(context.Background(), a.id)
	_, err = adminauth.CreateAdmin(context.Background(), h.pool, totpKey, adminauth.Grant{Account: acct, Login: a.login, Roles: []auth.Role{auth.RoleOps}})
	require.ErrorIs(t, err, adminauth.ErrAlreadyAdmin)
	require.Equal(t, 1, h.auditCount("admin_create", "user", a.id))

	// a new admin period: a new secret, and the devices of the old period are no longer trusted
	h.signIn(a, 0)
	require.Equal(t, 1, h.liveDevices(a.id))
	_, err = h.pool.Exec(context.Background(), `DELETE FROM admin_roles WHERE user_id = $1`, a.id)
	require.NoError(t, err)
	_, err = adminauth.CreateAdmin(context.Background(), h.pool, totpKey, adminauth.Grant{Account: acct, Login: a.login, Roles: []auth.Role{auth.RoleOps}})
	require.NoError(t, err)
	require.Equal(t, 0, h.liveDevices(a.id))
	var sealed2 []byte
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT secret_enc FROM admin_second_factors WHERE user_id = $1`, a.id).Scan(&sealed2))
	require.NotEqual(t, sealed, sealed2)

	aiID := testenv.NewUser(t, h.pool, "ai")
	_, err = adminauth.CreateAdmin(context.Background(), h.pool, totpKey, adminauth.Grant{
		Account: adminauth.Account{ID: aiID, Kind: "ai"}, Roles: []auth.Role{auth.RoleOps}})
	require.ErrorIs(t, err, adminauth.ErrNotHuman)
	plain := h.newAdmin()
	acct, _ = h.accts.ByID(context.Background(), plain.id)
	_, err = adminauth.CreateAdmin(context.Background(), h.pool, totpKey, adminauth.Grant{Account: acct, Roles: []auth.Role{"root"}})
	require.Error(t, err)
	var n int
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT count(*) FROM admin_roles WHERE user_id = $1`, plain.id).Scan(&n))
	require.Zero(t, n)
}

// userToken signs a valid aud=user access token for userID (a logged-in user, not an admin token).
func userToken(t *testing.T, userID string, now time.Time) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: "human", RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{"user"}, ID: ids.NewULID(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
	}}).SignedString(jwtSecret)
	require.NoError(t, err)
	return tok
}

func base64URL(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

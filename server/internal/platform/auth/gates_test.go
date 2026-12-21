package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// statuses is a fake AccountStatus: users.status by id; a missing id is ErrUnknownAccount; fail makes every read fail.
type statuses struct {
	m     map[string]string
	fail  bool
	calls int
}

func (s *statuses) Status(_ context.Context, id string) (string, error) {
	s.calls++
	if s.fail {
		return "", errors.New("db down")
	}
	st, ok := s.m[id]
	if !ok {
		return "", ErrUnknownAccount
	}
	return st, nil
}

// gateFixture signs every kind of token the middlewares must tell apart, all at a fixed now.
type gateFixture struct {
	now                         time.Time
	user, banned, ghost, admin  string // user ids
	valid, expired, forged      string // aud=user access tokens
	refresh, bannedTok, ghostTk string
	adminTok, adminExpired      string
	revoked, adminRevoked       string // valid signatures, but on the (fake) revocation list
	gates                       Gates
	accounts                    *statuses
	logs                        bytes.Buffer
}

// revoking stands in for the Redis revocation list of JWT.Verify (covered against real Redis by
// cmd/api TestAuthGates_Integration/revoked): a token on the list is ErrInvalidToken, as JWT returns it.
type revoking struct {
	v    Verifier
	list map[string]bool
}

func (r revoking) Verify(ctx context.Context, tok string) (Principal, error) {
	if r.list[tok] {
		return Principal{}, ErrInvalidToken
	}
	return r.v.Verify(ctx, tok)
}

// emptyHeader asks get for an Authorization header with an empty value (present, not absent).
const emptyHeader = "\x00empty"

func newGateFixture(t *testing.T) *gateFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := &gateFixture{now: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
	f.user, f.banned, f.ghost, f.admin = ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()
	in := f.now.Add(15 * time.Minute)
	f.valid = sign(t, secret, jwt.SigningMethodHS256, claims(f.user, "user", "human", in))
	f.expired = sign(t, secret, jwt.SigningMethodHS256, claims(f.user, "user", "human", f.now.Add(-time.Second)))
	f.forged = sign(t, []byte("another-secret-another-secret-xx"), jwt.SigningMethodHS256, claims(f.user, "user", "human", in)) // gitleaks:allow
	// a refresh token as account.Tokens signs it: aud=refresh, no kind
	f.refresh = func() string {
		s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Subject: f.user, Audience: jwt.ClaimStrings{"refresh"}, ID: ids.NewULID(), ExpiresAt: jwt.NewNumericDate(f.now.Add(time.Hour)),
		}).SignedString(secret)
		require.NoError(t, err)
		return s
	}()
	f.bannedTok = sign(t, secret, jwt.SigningMethodHS256, claims(f.banned, "user", "human", in))
	f.ghostTk = sign(t, secret, jwt.SigningMethodHS256, claims(f.ghost, "user", "human", in))
	f.adminTok = sign(t, secret, jwt.SigningMethodHS256, claims(f.admin, "admin", "human", in))
	f.adminExpired = sign(t, secret, jwt.SigningMethodHS256, claims(f.admin, "admin", "human", f.now.Add(-time.Second)))
	f.revoked = sign(t, secret, jwt.SigningMethodHS256, claims(f.user, "user", "human", in))
	f.adminRevoked = sign(t, secret, jwt.SigningMethodHS256, claims(f.admin, "admin", "human", in))
	nowFn := func() time.Time { return f.now }
	list := map[string]bool{f.revoked: true, f.adminRevoked: true}
	f.accounts = &statuses{m: map[string]string{f.user: "normal", f.banned: StatusBanned, f.admin: "normal"}}
	f.gates = Gates{
		User:     revoking{&JWT{Secret: secret, Now: nowFn}, list},
		Admin:    revoking{&JWT{Secret: secret, Audience: "admin", Now: nowFn}, list},
		Accounts: f.accounts,
		Log:      slog.New(slog.NewJSONHandler(&f.logs, nil)),
	}
	return f
}

// engine mounts GET /r behind mw; the handler answers 200 with the caller's id, or "guest".
func engine(mw gin.HandlerFunc) *gin.Engine {
	e := gin.New()
	e.GET("/r", mw, func(c *gin.Context) {
		if p, ok := FromContext(c.Request.Context()); ok {
			c.String(http.StatusOK, p.UserID)
			return
		}
		c.String(http.StatusOK, "guest")
	})
	return e
}

type answer struct {
	status int
	code   string // error code, or the 200 body
}

func get(t *testing.T, e *gin.Engine, authz string) answer {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/r", nil)
	r = r.WithContext(logging.WithRequestID(r.Context(), "req-12345678"))
	if authz != "" {
		if authz == emptyHeader {
			r.Header["Authorization"] = []string{""}
		} else {
			r.Header.Set("Authorization", authz)
		}
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		return answer{w.Code, w.Body.String()}
	}
	var b struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
	require.NotEmpty(t, b.Message, "error message")
	require.Equal(t, "req-12345678", b.RequestID)
	return answer{w.Code, b.Code}
}

// badHeaders are headers that are present but must never be accepted, by any gate.
func (f *gateFixture) badHeaders() map[string]string {
	return map[string]string{
		"expired":            "Bearer " + f.expired,
		"forged":             "Bearer " + f.forged,
		"refresh as access":  "Bearer " + f.refresh,
		"not a JWT":          "Bearer not-a-jwt",
		"no Bearer scheme":   "Basic dXNlcjpwYXNz", // gitleaks:allow
		"Bearer, no token":   "Bearer ",
		"empty header":       emptyHeader,
		"revoked":            "Bearer " + f.revoked,
		"admin token (user)": "Bearer " + f.adminTok,
	}
}

func TestOptional(t *testing.T) {
	f := newGateFixture(t)
	e := engine(f.gates.Optional())

	require.Equal(t, answer{200, "guest"}, get(t, e, ""), "no header → guest, no principal")
	require.Equal(t, answer{200, f.user}, get(t, e, "Bearer "+f.valid), "valid token → caller in the context")
	require.Equal(t, answer{200, f.banned}, get(t, e, "Bearer "+f.bannedTok), "reads do not check bans")
	for name, h := range f.badHeaders() {
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, h), "%s: never a silent guest", name)
	}
	require.Zero(t, f.accounts.calls, "Optional never reads the account status")
}

func TestRequired(t *testing.T) {
	f := newGateFixture(t)
	e := engine(f.gates.Required())

	require.Equal(t, answer{401, "LOGIN_REQUIRED"}, get(t, e, ""))
	require.Equal(t, answer{200, f.user}, get(t, e, "Bearer "+f.valid))
	for name, h := range f.badHeaders() {
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, h), name)
	}
}

func TestRequireActive(t *testing.T) {
	f := newGateFixture(t)
	e := engine(f.gates.Active())

	require.Equal(t, answer{401, "LOGIN_REQUIRED"}, get(t, e, ""), "no token on a user write stays LOGIN_REQUIRED")
	require.Zero(t, f.accounts.calls, "a guest is refused before any status read")
	for name, h := range f.badHeaders() {
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, h), name)
	}
	require.Zero(t, f.accounts.calls, "a bad token is refused before any status read")

	require.Equal(t, answer{200, f.user}, get(t, e, "Bearer "+f.valid))
	require.Equal(t, answer{403, "ACCOUNT_BANNED"}, get(t, e, "Bearer "+f.bannedTok), "banned → 403")
	require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, "Bearer "+f.ghostTk), "account does not exist → 401")
	for _, st := range []string{"restricted", "muted"} {
		f.accounts.m[f.user] = st
		require.Equal(t, answer{200, f.user}, get(t, e, "Bearer "+f.valid), "%s is not a ban", st)
	}

	f.accounts.fail = true
	require.Equal(t, answer{500, "INTERNAL"}, get(t, e, "Bearer "+f.valid), "status unreadable → not served")
	require.Contains(t, f.logs.String(), "db down", "the cause of the 500 is logged")
	require.NotContains(t, f.logs.String(), f.valid, "never the token")
}

func TestGatesPanicAtMountWithoutDeps(t *testing.T) {
	require.Panics(t, func() { Gates{User: &JWT{Secret: secret}}.Active() }, "no AccountStatus")
	require.Panics(t, func() { Gates{User: &JWT{Secret: secret}}.AdminOnly() }, "no admin verifier")
}

func TestAdmin(t *testing.T) {
	f := newGateFixture(t)
	e := engine(f.gates.AdminOnly())

	require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, ""), "admin route, no token → UNAUTHENTICATED, not the guest prompt")
	require.Equal(t, answer{200, f.admin}, get(t, e, "Bearer "+f.adminTok))
	require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, "Bearer "+f.valid), "logged-in non-admin → 403")
	for name, h := range map[string]string{
		"expired admin token": "Bearer " + f.adminExpired,
		"expired user token":  "Bearer " + f.expired,
		"forged":              "Bearer " + f.forged,
		"refresh as access":   "Bearer " + f.refresh,
		"not a JWT":           "Bearer not-a-jwt",
		"no Bearer scheme":    "Basic dXNlcjpwYXNz", // gitleaks:allow
		"Bearer, no token":    "Bearer ",
		"empty header":        emptyHeader,
		"revoked admin token": "Bearer " + f.adminRevoked,
		"revoked user token":  "Bearer " + f.revoked,
	} {
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, h), name)
	}
}

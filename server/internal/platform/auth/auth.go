// Package auth verifies the access token and puts the caller into the request context (docs/conventions.md §7).
// Owner: agent A (platform). Token issuing (login, refresh, logout) belongs to the account module (agent B); this
// package only reads tokens, so every module checks them the same way.
//
// Which middleware goes on which route:
//
//	Optional       guest-callable reads that show more to a logged-in caller (getClaim, listBounties, …)
//	Required       reads that need login (getMe, getWallet, getBounty, …)
//	RequireActive  every write (it is Required plus the ban check)
//	AdminOp        every operation of the admin API /admin/api/v1 except its own login: the admin token and the
//	               roles of the operation (roles.go)
//	Admin          the admin token alone (no role); test probes only
//
// Gates bundles them; cmd/api builds one and passes it to the modules.
//
// The per-user request limit (ratelimit.user_per_minute, CI-A-009 (2b)) rides on the Verifier: cmd/api wraps its
// verifiers with Limited, and every middleware above applies the limit right after it has accepted a token. So a
// route is limited whenever it authenticates, whichever way its module mounts the middleware (see ratelimit.go).
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	goredis "github.com/redis/go-redis/v9"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// Principal is the authenticated caller.
type Principal struct {
	UserID string
	Kind   string // human | ai
}

// Verifier turns a bearer token into a Principal. Errors become 401 UNAUTHENTICATED.
type Verifier interface {
	Verify(ctx context.Context, token string) (Principal, error)
}

type ctxKey struct{}

// WithPrincipal stores p in ctx (used by the middleware and by tests).
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(logging.WithUserID(ctx, p.UserID), ctxKey{}, p)
}

// FromContext returns the caller, if the request was authenticated. Behind Optional, false means a guest.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// bearer reads the Authorization header. present is false only when there is no header at all (a guest); an empty
// or blank header is present. tok is "" when the header is there but is not "Bearer <token>".
func bearer(c *gin.Context) (tok string, present bool) {
	vals, present := c.Request.Header["Authorization"]
	if !present {
		return "", false
	}
	h := ""
	if len(vals) > 0 {
		h = vals[0]
	}
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok {
		return "", true
	}
	return tok, true
}

// authenticate verifies the token of a present header. ok is false after it has written 401 UNAUTHENTICATED.
func authenticate(c *gin.Context, v Verifier, tok string) (Principal, bool) {
	if tok == "" {
		httpx.WriteError(c, yterr.ErrUnauthenticated)
		return Principal{}, false
	}
	p, err := v.Verify(c.Request.Context(), tok)
	if err != nil {
		httpx.WriteError(c, yterr.ErrUnauthenticated.Wrap(err))
		return Principal{}, false
	}
	return p, true
}

func setPrincipal(c *gin.Context, p Principal) {
	c.Request = c.Request.WithContext(WithPrincipal(c.Request.Context(), p))
}

// Required rejects requests without a valid token: no Authorization header → 401 LOGIN_REQUIRED (guest, the client
// opens the login prompt); a bad, expired or revoked token → 401 UNAUTHENTICATED. It does not read the ban state:
// writes use RequireActive.
func Required(v Verifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		tok, present := bearer(c)
		if !present {
			httpx.WriteError(c, yterr.ErrLoginRequired)
			return
		}
		p, ok := authenticate(c, v, tok)
		if !ok || !admit(c, v, p) {
			return
		}
		setPrincipal(c, p)
		c.Next()
	}
}

// Optional is for the guest-callable reads that show more to a logged-in caller (CI-044): no Authorization header →
// guest (no principal; FromContext reports false); a valid token → the caller is in the context; a header that is
// present but not acceptable (expired, forged, revoked, a refresh token, no Bearer scheme) → 401 UNAUTHENTICATED,
// never a silent guest view, so the client refreshes its token and retries.
func Optional(v Verifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		tok, present := bearer(c)
		if !present {
			c.Next()
			return
		}
		p, ok := authenticate(c, v, tok)
		if !ok || !admit(c, v, p) {
			return
		}
		setPrincipal(c, p)
		c.Next()
	}
}

// AccountStatus reads an account's current status (users.status: normal | banned | restricted | muted) from the
// source of truth, PostgreSQL: bans are never read from the token (docs/conventions.md §7). The implementation is
// wired in cmd/api, so no module reads another module's users table.
type AccountStatus interface {
	// Status returns ErrUnknownAccount when the account does not exist.
	Status(ctx context.Context, userID string) (string, error)
}

// StatusBanned is the users.status of a banned account.
const StatusBanned = "banned"

// ErrUnknownAccount is returned by AccountStatus when the token's subject has no account; it becomes 401.
var ErrUnknownAccount = errors.New("unknown account")

// RequireActive is Required plus the ban check, for every write (CI-B-001): no header → 401 LOGIN_REQUIRED; a bad
// token → 401 UNAUTHENTICATED; over the per-user limit → 429 RATE_LIMITED (Limited); an account that does not exist →
// 401 UNAUTHENTICATED; a banned account → 403 ACCOUNT_BANNED. The status is read on every request, before the handler opens a transaction (one short pool read,
// never inside db.InTx). A read error is 500 and the request is not served: a ban must not be skipped; the cause is
// logged to log (may be nil), never the token.
func RequireActive(v Verifier, s AccountStatus, log *slog.Logger) gin.HandlerFunc {
	if v == nil || s == nil {
		panic("auth.RequireActive: nil Verifier or AccountStatus") // fail at mount time, not on the first request
	}
	return func(c *gin.Context) {
		tok, present := bearer(c)
		if !present {
			httpx.WriteError(c, yterr.ErrLoginRequired)
			return
		}
		p, ok := authenticate(c, v, tok)
		if !ok || !admit(c, v, p) { // before the status read: a refused request costs no database work
			return
		}
		status, err := s.Status(c.Request.Context(), p.UserID)
		switch {
		case errors.Is(err, ErrUnknownAccount):
			httpx.WriteError(c, yterr.ErrUnauthenticated.Wrap(err))
			return
		case err != nil:
			if log != nil {
				log.ErrorContext(c.Request.Context(), "auth: account status read failed", "err", err.Error())
			}
			httpx.WriteError(c, fmt.Errorf("auth: account status: %w", err))
			return
		case status == StatusBanned:
			httpx.WriteError(c, yterr.ErrAccountBanned)
			return
		}
		setPrincipal(c, p)
		c.Next()
	}
}

// Admin guards the admin API (/admin/api/v1, aud=admin): no Authorization header → 401 UNAUTHENTICATED (the admin
// client goes to its own login page; the guest prompt LOGIN_REQUIRED does not apply, CI-044); a valid admin token →
// the caller is in the context; a valid user-audience token (a logged-in non-admin) → 403 FORBIDDEN; anything else
// → 401 UNAUTHENTICATED. It checks no role: a contract operation of the admin API is mounted with AdminOp (roles.go),
// which does all of this and the role check in one middleware.
func Admin(admin, user Verifier) gin.HandlerFunc {
	if admin == nil || user == nil {
		panic("auth.Admin: nil Verifier") // fail at mount time, not on the first request
	}
	return func(c *gin.Context) {
		p, ok := adminPrincipal(c, admin, user)
		if !ok {
			return
		}
		setPrincipal(c, p)
		c.Next()
	}
}

// adminPrincipal is the token step of Admin and AdminOp. ok is false after it has written the answer.
func adminPrincipal(c *gin.Context, admin, user Verifier) (Principal, bool) {
	tok, _ := bearer(c)
	if tok == "" {
		httpx.WriteError(c, yterr.ErrUnauthenticated)
		return Principal{}, false
	}
	p, err := admin.Verify(c.Request.Context(), tok)
	if err != nil {
		if _, uerr := user.Verify(c.Request.Context(), tok); uerr == nil {
			httpx.WriteError(c, yterr.ErrForbidden)
			return Principal{}, false
		}
		httpx.WriteError(c, yterr.ErrUnauthenticated.Wrap(err))
		return Principal{}, false
	}
	if !admit(c, admin, p) {
		return Principal{}, false
	}
	return p, true
}

// Gates bundles what cmd/api builds once, so a module needs one Deps field to mount any middleware of this package.
type Gates struct {
	User     Verifier      // aud=user access tokens
	Admin    Verifier      // aud=admin access tokens
	Accounts AccountStatus // ban state, read from PostgreSQL
	Roles    RoleSource    // admin roles, read on every admin request (AdminOp)
	Log      *slog.Logger  // RequireActive logs a failed status read here (may be nil)
}

// Required is Required(g.User): reads that need login.
func (g Gates) Required() gin.HandlerFunc { return Required(g.User) }

// Optional is Optional(g.User): guest-callable reads.
func (g Gates) Optional() gin.HandlerFunc { return Optional(g.User) }

// Active is RequireActive(g.User, g.Accounts): every write.
func (g Gates) Active() gin.HandlerFunc { return RequireActive(g.User, g.Accounts, g.Log) }

// AdminOnly is Admin(g.Admin, g.User): the admin token without a role check. Contract operations use AdminOp.
func (g Gates) AdminOnly() gin.HandlerFunc { return Admin(g.Admin, g.User) }

// Claims are the access-token claims of docs/conventions.md §7.
type Claims struct {
	Kind string `json:"kind"`
	jwt.RegisteredClaims
}

// JWT verifies HS256 access tokens whose aud is Audience ("user" when empty, "admin" for the admin API). When Redis
// is set, a token whose jti is in the revocation list (yt:jwt:revoked:<jti>, written by logout) is rejected; if Redis
// is down the check is skipped and logged, because Redis is an accelerator only and the token lives at most 15
// minutes.
type JWT struct {
	Secret   []byte
	Audience string // "" = "user"
	Redis    *goredis.Client
	NS       ns.NS
	Now      func() time.Time
	Log      *slog.Logger
}

// ErrInvalidToken is returned for every token that is not acceptable.
var ErrInvalidToken = errors.New("invalid token")

func (j *JWT) audience() string {
	if j.Audience == "" {
		return "user"
	}
	return j.Audience
}

// Verify implements Verifier.
func (j *JWT) Verify(ctx context.Context, token string) (Principal, error) {
	if len(j.Secret) == 0 {
		return Principal{}, errors.New("YT_JWT_SECRET is not set")
	}
	opts := []jwt.ParserOption{
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithAudience(j.audience()), jwt.WithExpirationRequired(),
	}
	if j.Now != nil {
		opts = append(opts, jwt.WithTimeFunc(j.Now))
	}
	var cl Claims
	_, err := jwt.ParseWithClaims(token, &cl, func(*jwt.Token) (any, error) { return j.Secret, nil }, opts...)
	if err != nil {
		return Principal{}, ErrInvalidToken
	}
	// jti is required (conventions §7): without it the token could not be revoked by logout
	if !ids.ValidULID(cl.Subject) || (cl.Kind != "human" && cl.Kind != "ai") || cl.ID == "" {
		return Principal{}, ErrInvalidToken
	}
	if j.Redis != nil {
		n, err := j.Redis.Exists(ctx, j.NS.RedisKey("jwt", "revoked", cl.ID)).Result()
		switch {
		case err != nil:
			if j.Log != nil {
				j.Log.WarnContext(ctx, "auth: revocation check skipped, redis unavailable", "err", err.Error())
			}
		case n > 0:
			return Principal{}, ErrInvalidToken
		}
	}
	return Principal{UserID: cl.Subject, Kind: cl.Kind}, nil
}

// Package auth verifies the access token and puts the caller into the request context (docs/conventions.md §7).
// Owner: agent A (platform). Token issuing (login, refresh, logout) belongs to the account module (agent B); this
// package only reads tokens, so every module checks them the same way.
package auth

import (
	"context"
	"errors"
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

// FromContext returns the caller, if the request was authenticated.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// Required rejects requests without a valid token: no Authorization header → 401 LOGIN_REQUIRED (guest, the client
// opens the login prompt); a bad or expired token → 401 UNAUTHENTICATED.
func Required(v Verifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.GetHeader("Authorization")
		if h == "" {
			httpx.WriteError(c, yterr.ErrLoginRequired)
			return
		}
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || tok == "" {
			httpx.WriteError(c, yterr.ErrUnauthenticated)
			return
		}
		p, err := v.Verify(c.Request.Context(), tok)
		if err != nil {
			httpx.WriteError(c, yterr.ErrUnauthenticated.Wrap(err))
			return
		}
		c.Request = c.Request.WithContext(WithPrincipal(c.Request.Context(), p))
		c.Next()
	}
}

// Claims are the access-token claims of docs/conventions.md §7.
type Claims struct {
	Kind string `json:"kind"`
	jwt.RegisteredClaims
}

// JWT verifies HS256 access tokens with aud=user. When Redis is set, a token whose jti is in the revocation list
// (yt:jwt:revoked:<jti>, written by logout) is rejected; if Redis is down the check is skipped and logged, because
// Redis is an accelerator only and the token lives at most 15 minutes.
type JWT struct {
	Secret []byte
	Redis  *goredis.Client
	NS     ns.NS
	Now    func() time.Time
	Log    *slog.Logger
}

// ErrInvalidToken is returned for every token that is not acceptable.
var ErrInvalidToken = errors.New("invalid token")

// Verify implements Verifier.
func (j *JWT) Verify(ctx context.Context, token string) (Principal, error) {
	if len(j.Secret) == 0 {
		return Principal{}, errors.New("YT_JWT_SECRET is not set")
	}
	opts := []jwt.ParserOption{
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithAudience("user"), jwt.WithExpirationRequired(),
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

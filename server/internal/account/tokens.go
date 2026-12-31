package account

import (
	"context"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// Token audiences (docs/phase1-a2-brief.md, token contract). auth.JWT accepts only audUser, so a refresh token can
// never be used as an access token.
const (
	audUser    = "user"
	audRefresh = "refresh"
)

// MaxAccessTTL is the longest access-token life this issuer signs, whatever config_params says: the verifier only
// checks that exp is in the future, and a revoked-but-unchecked token (Redis down, fail open) lives at most this long.
const MaxAccessTTL = 15 * time.Minute

// Tokens signs and parses HS256 tokens with the key of auth.JWT (YT_JWT_SECRET). The key is never logged.
type Tokens struct {
	Secret []byte
	Clock  clock.Clock
}

// Pair is one issued access + refresh token.
type Pair struct {
	Access, Refresh string
	AccessTTL       time.Duration
}

// Issue signs a new access token (aud user, kind, at most MaxAccessTTL) and refresh token (aud refresh), each with
// its own jti.
func (t *Tokens) Issue(userID, kind string, accessTTL, refreshTTL time.Duration) (Pair, error) {
	if len(t.Secret) == 0 {
		return Pair{}, errors.New("YT_JWT_SECRET is not set")
	}
	if accessTTL <= 0 || accessTTL > MaxAccessTTL {
		accessTTL = MaxAccessTTL
	}
	now := t.Clock.Now().Truncate(time.Second) // NumericDate has second precision; keep exp − iat exact
	access, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: kind, RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{audUser}, ID: ids.NewULID(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(accessTTL)),
	}}).SignedString(t.Secret)
	if err != nil {
		return Pair{}, err
	}
	refresh, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{audRefresh}, ID: ids.NewULID(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(refreshTTL)),
	}).SignedString(t.Secret)
	if err != nil {
		return Pair{}, err
	}
	return Pair{Access: access, Refresh: refresh, AccessTTL: accessTTL}, nil
}

// TokenInfo is what the service needs from a verified token.
type TokenInfo struct {
	UserID string
	JTI    string
	Exp    time.Time
	// Lifetime is exp − iat: the life the token was issued with (0 without iat). The refresh cookie's Max-Age.
	Lifetime time.Duration
}

var errBadToken = errors.New("invalid token")

// parse verifies signature (HS256 only), audience, expiry, subject and jti.
func (t *Tokens) parse(token, aud string) (TokenInfo, error) {
	if len(t.Secret) == 0 {
		return TokenInfo{}, errors.New("YT_JWT_SECRET is not set")
	}
	var cl jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(token, &cl, func(*jwt.Token) (any, error) { return t.Secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithAudience(aud),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(t.Clock.Now))
	if err != nil || !ids.ValidULID(cl.Subject) || cl.ID == "" {
		return TokenInfo{}, errBadToken
	}
	info := TokenInfo{UserID: cl.Subject, JTI: cl.ID, Exp: cl.ExpiresAt.UTC()}
	if cl.IssuedAt != nil {
		info.Lifetime = cl.ExpiresAt.Sub(cl.IssuedAt.Time)
	}
	return info, nil
}

// ParseRefresh verifies a refresh token. It does not check revocation (see Revocations.Consume).
func (t *Tokens) ParseRefresh(token string) (TokenInfo, error) { return t.parse(token, audRefresh) }

// ParseAccess reads the jti and expiry of an access token that auth.Required has already verified.
func (t *Tokens) ParseAccess(token string) (TokenInfo, error) { return t.parse(token, audUser) }

// errRevocationUnavailable means Redis cannot be reached (or is not configured).
var errRevocationUnavailable = errors.New("revocation store unavailable")

// Revocations is the jti denylist in Redis, under the key auth.JWT reads: yt[:<ns>]:jwt:revoked:<jti>. Each entry
// lives as long as the token it revokes, so the list never grows past the live tokens.
type Revocations struct {
	Redis *goredis.Client
	NS    ns.NS
}

func (r *Revocations) key(jti string) string { return r.NS.RedisKey("jwt", "revoked", jti) }

// ttl is the remaining life of a token expiring at exp, at least one second (a zero TTL would mean "no expiry").
func ttl(now, exp time.Time) time.Duration {
	d := exp.Sub(now)
	if d < time.Second {
		d = time.Second
	}
	return d
}

// Revoke adds jti for the remaining life of the token. Revoking twice is harmless.
func (r *Revocations) Revoke(ctx context.Context, jti string, now, exp time.Time) error {
	if r.Redis == nil {
		return errRevocationUnavailable
	}
	if err := r.Redis.Set(ctx, r.key(jti), "1", ttl(now, exp)).Err(); err != nil {
		return errors.Join(errRevocationUnavailable, err)
	}
	return nil
}

// Consume revokes jti and reports whether this call did it (SET NX). It is the refresh-token rotation step: of two
// requests presenting the same refresh token, exactly one gets true. Redis unavailable → error (fail closed).
func (r *Revocations) Consume(ctx context.Context, jti string, now, exp time.Time) (bool, error) {
	if r.Redis == nil {
		return false, errRevocationUnavailable
	}
	ok, err := r.Redis.SetNX(ctx, r.key(jti), "1", ttl(now, exp)).Result()
	if err != nil {
		return false, errors.Join(errRevocationUnavailable, err)
	}
	return ok, nil
}

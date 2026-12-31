package account

import (
	"context"
	"errors"
	"strconv"
	"strings"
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

// refreshGrace: a refresh token presented again within this time after a refresh first used it still gets a new pair
// (CI-O-014, docs/conventions.md §7). A constant on purpose, not a config parameter.
const refreshGrace = 10 * time.Second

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

// The value of a denylist entry says who wrote it. Revoke (logout) writes revokedByLogout; Consume (a refresh) writes
// usedPrefix + the unix milliseconds of the first use, which is what the grace time is counted from (CI-O-014).
// auth.JWT only asks whether the key exists, so the value does not change what an access-token check sees.
const (
	revokedByLogout = "1"
	usedPrefix      = "u:"
)

// Revoke adds jti for the remaining life of the token. Revoking twice is harmless. It overwrites a refresh's mark, so
// a token that logout revoked has no grace, even when a refresh used it a moment before.
func (r *Revocations) Revoke(ctx context.Context, jti string, now, exp time.Time) error {
	if r.Redis == nil {
		return errRevocationUnavailable
	}
	if err := r.Redis.Set(ctx, r.key(jti), revokedByLogout, ttl(now, exp)).Err(); err != nil {
		return errors.Join(errRevocationUnavailable, err)
	}
	return nil
}

// Consume marks jti as used by a refresh at now, unless it is already on the denylist (one SET NX GET, Redis 7: the
// check and the write are one step). first is true when this call wrote the mark. Otherwise usedAt is the time of the
// first use when a refresh wrote the entry, and the zero time when logout did (or the value is not a mark). Redis
// unavailable → error (fail closed).
func (r *Revocations) Consume(ctx context.Context, jti string, now, exp time.Time) (first bool, usedAt time.Time, err error) {
	if r.Redis == nil {
		return false, time.Time{}, errRevocationUnavailable
	}
	mark := usedPrefix + strconv.FormatInt(now.UnixMilli(), 10)
	old, err := r.Redis.SetArgs(ctx, r.key(jti), mark, goredis.SetArgs{Mode: "NX", TTL: ttl(now, exp), Get: true}).Result()
	if errors.Is(err, goredis.Nil) {
		return true, time.Time{}, nil // there was no entry: this call wrote the mark
	}
	if err != nil {
		return false, time.Time{}, errors.Join(errRevocationUnavailable, err)
	}
	ms, ok := strings.CutPrefix(old, usedPrefix)
	if !ok {
		return false, time.Time{}, nil // revoked by logout
	}
	n, perr := strconv.ParseInt(ms, 10, 64)
	if perr != nil {
		return false, time.Time{}, nil
	}
	return false, time.UnixMilli(n), nil
}

package adminauth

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

// Admin token audiences (docs/conventions.md §7). auth.JWT{Audience: "admin"} accepts only audAdmin, so an admin
// refresh token is never an access token, and neither is accepted by the user API (aud user) or its refresh (aud
// refresh).
const (
	audAdmin        = "admin"
	audAdminRefresh = "admin_refresh"
)

// maxAccessTTL bounds the admin access token whatever config_params says (as the user issuer does).
const maxAccessTTL = 15 * time.Minute

// tokens signs and parses HS256 admin tokens with the key of auth.JWT (YT_JWT_SECRET).
type tokens struct {
	secret []byte
	clock  clock.Clock
}

type pair struct {
	access, refresh string
	accessTTL       time.Duration
}

// issue signs an access token (aud admin, kind human) and a refresh token (aud admin_refresh) that expires at
// refreshExp: the sign-in's time plus auth.admin_refresh_ttl_hours, carried over unchanged by every rotation, so a
// refresh never extends the shift (CI-A-035 (2)).
func (t *tokens) issue(userID string, accessTTL time.Duration, refreshExp time.Time) (pair, error) {
	if len(t.secret) == 0 {
		return pair{}, errors.New("YT_JWT_SECRET is not set")
	}
	if accessTTL <= 0 || accessTTL > maxAccessTTL {
		accessTTL = maxAccessTTL
	}
	now := t.clock.Now().Truncate(time.Second)
	access, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{Kind: "human", RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{audAdmin}, ID: ids.NewULID(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(accessTTL)),
	}}).SignedString(t.secret)
	if err != nil {
		return pair{}, err
	}
	refresh, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject: userID, Audience: jwt.ClaimStrings{audAdminRefresh}, ID: ids.NewULID(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(refreshExp.Truncate(time.Second)),
	}).SignedString(t.secret)
	if err != nil {
		return pair{}, err
	}
	return pair{access: access, refresh: refresh, accessTTL: accessTTL}, nil
}

type tokenInfo struct {
	userID, jti string
	exp         time.Time
}

var errBadToken = errors.New("invalid token")

func (t *tokens) parse(token, aud string) (tokenInfo, error) {
	if len(t.secret) == 0 {
		return tokenInfo{}, errors.New("YT_JWT_SECRET is not set")
	}
	var cl jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(token, &cl, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithAudience(aud),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(t.clock.Now))
	if err != nil || !ids.ValidULID(cl.Subject) || cl.ID == "" {
		return tokenInfo{}, errBadToken
	}
	return tokenInfo{userID: cl.Subject, jti: cl.ID, exp: cl.ExpiresAt.UTC()}, nil
}

func (t *tokens) parseRefresh(token string) (tokenInfo, error) {
	return t.parse(token, audAdminRefresh)
}
func (t *tokens) parseAccess(token string) (tokenInfo, error) { return t.parse(token, audAdmin) }

// ── Revocation: the jti denylist auth.JWT reads (yt:jwt:revoked:<jti>), with the refresh grace of CI-O-014 ──

// refreshGrace: a refresh token presented again within this time after a refresh first used it still gets a new
// pair (docs/conventions.md §7, as refreshToken). A constant, not a parameter.
const refreshGrace = 10 * time.Second

var errRevocationUnavailable = errors.New("revocation store unavailable")

// errRefreshSpent: the refresh token is on the denylist and out of its grace (used too long ago, or logged out).
var errRefreshSpent = errors.New("refresh token already used")

const (
	revokedByLogout = "1"
	usedPrefix      = "u:"
)

type revocations struct {
	redis *goredis.Client
	ns    ns.NS
}

func (r *revocations) key(jti string) string { return r.ns.RedisKey("jwt", "revoked", jti) }

func ttl(now, exp time.Time) time.Duration {
	if d := exp.Sub(now); d >= time.Second {
		return d
	}
	return time.Second
}

// revoke puts jti on the denylist for the token's remaining life; it overwrites a refresh's mark (no grace after
// logout).
func (r *revocations) revoke(ctx context.Context, jti string, now, exp time.Time) error {
	if r.redis == nil {
		return errRevocationUnavailable
	}
	if err := r.redis.Set(ctx, r.key(jti), revokedByLogout, ttl(now, exp)).Err(); err != nil {
		return errors.Join(errRevocationUnavailable, err)
	}
	return nil
}

// consume marks jti as used by a refresh at now unless it is on the list already (SET NX GET). first: this call wrote
// the mark; otherwise usedAt is the first use (zero when logout revoked it). Redis down → error (fail closed).
func (r *revocations) consume(ctx context.Context, jti string, now, exp time.Time) (first bool, usedAt time.Time, err error) {
	if r.redis == nil {
		return false, time.Time{}, errRevocationUnavailable
	}
	mark := usedPrefix + strconv.FormatInt(now.UnixMilli(), 10)
	old, err := r.redis.SetArgs(ctx, r.key(jti), mark, goredis.SetArgs{Mode: "NX", TTL: ttl(now, exp), Get: true}).Result()
	if errors.Is(err, goredis.Nil) {
		return true, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, errors.Join(errRevocationUnavailable, err)
	}
	ms, ok := strings.CutPrefix(old, usedPrefix)
	if !ok {
		return false, time.Time{}, nil
	}
	n, perr := strconv.ParseInt(ms, 10, 64)
	if perr != nil {
		return false, time.Time{}, nil
	}
	return false, time.UnixMilli(n), nil
}

// inGrace: a refresh first used the token at usedAt (zero = revoked by logout, no grace) and now is at most
// refreshGrace later.
func inGrace(now, usedAt time.Time) bool { return !usedAt.IsZero() && now.Sub(usedAt) <= refreshGrace }

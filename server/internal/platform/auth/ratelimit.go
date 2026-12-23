package auth

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
)

// UserPerMinuteKey is the config_params key of how many requests one logged-in caller may make in any 60 seconds
// (migration 0002, "登录用户每分钟请求数"; owner decision on CI-A-009 (2b), 2026-12-23). The edge Nginx limits every
// request by client address (zone yt_ip, ratelimit.ip_per_minute); this limit is per account, so many users behind one
// address do not share it, and one user cannot spread past it over many addresses.
const UserPerMinuteKey = "ratelimit.user_per_minute"

// Limiter actions (the key is yt:<ns>:rl:<action>:<user id>): user and admin tokens count in separate buckets.
const (
	ActionUser  = "user"
	ActionAdmin = "admin"
)

// RateLimiter admits or refuses one request of subject for action: at most limit per window, and when refused, the
// wait until a slot frees up. cmd/api passes the sliding-window limiter of module claim (claim.Limiter: one Lua
// script on Redis, so concurrent requests cannot both take the last slot; when Redis is down or slower than 200 ms, an
// in-process window at half the limit, architecture 11.3 "限流退到进程内；写接口偏严"). platform does not import
// claim (AGENTS.md §3).
type RateLimiter interface {
	Allow(ctx context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration)
}

// IntParams reads an integer config_params value (params.Reader in production: a 30 s in-memory cache over the pool).
type IntParams interface {
	Int(ctx context.Context, key string) (int64, error)
}

// Limited returns v with the per-user request limit attached: each middleware of this package that accepts a token
// from it (Required, Optional, RequireActive, and Admin for its admin verifier) then admits the caller through l,
// at most ratelimit.user_per_minute requests per user id in any minute, or answers 429 RATE_LIMITED with Retry-After
// before any handler, ban check or database work. Verify itself is unchanged, so Admin's "is this a user token?"
// probe through the user verifier is not counted.
//
// The parameter is read on every authenticated request, outside any transaction (a cache hit almost always). A read
// error or a value below 1 is 500: a broken parameter is a contract bug, and the same rule holds for the per-address
// auth limit (account.ipLimit).
//
// Costs during a Redis outage (review of CI-A-009 (2b)): the limiter waits up to 200 ms for Redis on every call and has
// no circuit breaker, so while Redis hangs (no answer instead of a refused connection) every authenticated request,
// reads included, is up to about 200 ms slower before it falls back (the revocation check of JWT waits once more). The
// fallback halves the limit for reads as well as writes, and the in-process window holds at most 100,000 users per
// action per instance: past that, a new user gets 429 until the window is swept (claim.Limiter).
func Limited(v Verifier, action string, l RateLimiter, p IntParams) Verifier {
	if v == nil || l == nil || p == nil || action == "" {
		panic("auth.Limited: nil Verifier, RateLimiter or IntParams, or empty action") // fail at wiring time
	}
	return &limitedVerifier{Verifier: v, action: action, limiter: l, params: p}
}

type limitedVerifier struct {
	Verifier
	action  string
	limiter RateLimiter
	params  IntParams
}

// admit applies the per-user limit of v (if v came from Limited) to the accepted caller p. It returns false after it
// has written the error.
func admit(c *gin.Context, v Verifier, p Principal) bool {
	lv, ok := v.(*limitedVerifier)
	if !ok {
		return true
	}
	ctx := c.Request.Context()
	n, err := lv.params.Int(ctx, UserPerMinuteKey)
	if err == nil && n < 1 {
		err = fmt.Errorf("config_params %q must be positive, got %d", UserPerMinuteKey, n)
	}
	if err != nil {
		httpx.WriteError(c, fmt.Errorf("auth: per-user limit: %w", err))
		return false
	}
	if ok, wait := lv.limiter.Allow(ctx, lv.action, p.UserID, n, time.Minute); !ok {
		httpx.WriteError(c, yterr.ErrRateLimited.WithHeader("Retry-After", retryAfter(wait)))
		return false
	}
	return true
}

// retryAfter is the Retry-After value for a wait: whole seconds, rounded up, at least 1.
func retryAfter(wait time.Duration) string {
	return strconv.FormatInt(max(int64(math.Ceil(wait.Seconds())), 1), 10)
}

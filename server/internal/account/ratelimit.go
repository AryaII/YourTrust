package account

import (
	"context"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
)

// IPPerMinuteKey is the config_params key of how many register calls, and separately how many login calls, one client
// address may make in any 60 seconds (PRD 13.3 "同一 IP 每分钟最多 10 次"; owner decision on CI-B-011 (3): the two
// routes are counted separately). The edge Nginx has a similar limit (zone yt_login); this one also holds when a
// request reaches the API without the edge, when several gateways run, and it answers in the standard error body.
const IPPerMinuteKey = "auth.ip_per_minute"

// RateLimiter admits or refuses one request of subject for action: at most limit per window. It is the sliding-window
// limiter of module claim (claim.Limiter: Redis Lua script, in-process fallback at half the limit when Redis is down);
// cmd/api passes it in, so this module does not import claim (AGENTS.md §3).
type RateLimiter interface {
	Allow(ctx context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration)
}

// IntParams reads an integer config_params value (params.Reader in production).
type IntParams interface {
	Int(ctx context.Context, key string) (int64, error)
}

// ipLimit is the per-address limit in front of register and login. It runs before the body is read, so a refused
// request costs no JSON decoding, no database write and no password hash (the parameter read is served from the
// params cache almost always). Every request counts, valid or not: the limit is on attempts. A nil limiter (module
// tests) admits everything.
func ipLimit(l RateLimiter, p IntParams, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if l == nil {
			return
		}
		ctx := c.Request.Context()
		n, err := p.Int(ctx, IPPerMinuteKey)
		if err == nil && n < 1 {
			err = fmt.Errorf("config_params %q must be positive, got %d", IPPerMinuteKey, n)
		}
		if err != nil {
			httpx.WriteError(c, err)
			c.Abort()
			return
		}
		if ok, wait := l.Allow(ctx, action, clientSubject(c.ClientIP()), n, time.Minute); !ok {
			httpx.WriteError(c, yterr.ErrRateLimited.WithHeader("Retry-After", retryAfter(wait)))
			c.Abort()
		}
	}
}

// clientSubject is the limit key of a client address. An IPv4 address (also written IPv4-in-IPv6) is used as is. An
// IPv6 address is reduced to its /64 network, because one client usually holds a whole /64 and could change the low
// 64 bits on every request. Something that is not an address is used as is.
//
// The address is gin's ClientIP. The API is published only through the edge Nginx (docker-compose: the server
// container has no published port), which overwrites X-Forwarded-For and X-Real-IP with the address it saw, so a
// client cannot choose its own key.
func clientSubject(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return a.String()
	}
	return p.String()
}

// retryAfter is the Retry-After value for a wait: whole seconds, rounded up, at least 1.
func retryAfter(wait time.Duration) string {
	return strconv.FormatInt(max(int64(math.Ceil(wait.Seconds())), 1), 10)
}

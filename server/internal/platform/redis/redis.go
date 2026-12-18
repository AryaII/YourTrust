// Package redis owns the go-redis client. Redis is an accelerator only (cache, counters, rate limits, in-flight
// idempotency marks); money and state never depend on it (AGENTS.md §8). Build keys with platform/ns.NS.RedisKey.
package redis

import (
	"context"

	goredis "github.com/redis/go-redis/v9"
)

// Options are the connection settings from config.
type Options struct {
	Addr, Username, Password string
}

// New creates a client (no I/O).
func New(o Options) *goredis.Client {
	return goredis.NewClient(&goredis.Options{Addr: o.Addr, Username: o.Username, Password: o.Password})
}

// Ping checks the connection (readiness).
func Ping(ctx context.Context, c *goredis.Client) error { return c.Ping(ctx).Err() }

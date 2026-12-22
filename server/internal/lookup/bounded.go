package lookup

import (
	"context"
	"errors"
	"time"
)

// errRedisSlow is returned when Redis did not answer within redisTimeout.
var errRedisSlow = errors.New("redis did not answer in time")

// boundedRedis runs fn and stops waiting for it after d (the same helper as module claim's; modules may not share
// unexported code, CI-B-010 proposes a platform package). A context deadline alone is not enough: the platform
// client does not set ContextTimeoutEnabled, so go-redis v9 ignores it on the socket and waits for its own read
// timeout (3 s, with retries). A call that outlives d finishes in the background and its result is dropped. The
// goroutine sends its result before it cancels, so a finished call is never reported as slow.
// When the caller's own context ended first, its error is returned, not errRedisSlow.
func boundedRedis(parent context.Context, d time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, d)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- fn(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
			if err := parent.Err(); err != nil {
				return err
			}
			return errRedisSlow
		}
	}
}

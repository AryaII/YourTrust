package claim

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// PresignPerHour is how many presignUpload links one user may ask for in any 60 minutes (owner decision on CI-B-007
// (4), 2026-12-22). There is no config_params key for it yet (CI-B-007), so it is a constant.
const PresignPerHour = 30

// Limiter is a sliding-window rate limiter: at most limit admitted requests per subject in any window. It counts
// admitted requests only; a refused one does not extend the wait.
//
// Redis is the shared store: one Lua script prunes, counts and records atomically, so N parallel requests at a limit
// of N let exactly N through across every API instance (key yt:<ns>:rl:<action>:<subject>, conventions §10). The key's
// TTL is exactly one window, without the usual ±10% jitter: a TTL shorter than the window would drop admitted requests
// that still count. Redis is an accelerator here, never the source of truth for money or state (AGENTS.md §8): when it
// is absent or fails, the limiter falls back to an in-process window with half the limit (architecture 11.3: "限流退到
// 进程内；写接口偏严"), because each instance then counts on its own.
//
// Time is the app clock, not Redis TIME, so tests can use a fake clock; clock skew between instances only moves the
// window edges by that skew.
type Limiter struct {
	Redis *goredis.Client // nil: in-process only
	NS    ns.NS
	Clock clock.Clock
	Log   *slog.Logger

	// mem holds one in-process window per action (action → *memWindow), each with its own memWindowMax: subjects of
	// one action (for example unauthenticated addresses on login) cannot fill the map and lock out another action.
	mem      sync.Map
	lastWarn atomic.Int64 // unix nanoseconds of the last "Redis unavailable" warning
}

// slidingScript: KEYS[1] the window ZSET; ARGV[1] now (ms), ARGV[2] window (ms), ARGV[3] limit, ARGV[4] a unique
// member. Returns {1, 0} when admitted, or {0, ms until the oldest admitted request leaves the window}.
var slidingScript = goredis.NewScript(`
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - window)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[3]) then
  local oldest = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
  local wait = tonumber(oldest[2]) + window - now
  if wait < 1 then wait = 1 end
  if wait > window then wait = window end
  return {0, wait}
end
redis.call('ZADD', KEYS[1], now, ARGV[4])
redis.call('PEXPIRE', KEYS[1], window)
return {1, 0}
`)

// limiterRedisTimeout bounds the wait for the Lua script (boundedRedis). castVote and createComment call Allow inside
// their idempotency transaction, so a slow Redis must not hold a pool connection for the client's 3 s read timeout; a
// call that takes longer falls back to the in-process window (stricter), and if it still lands in Redis later the
// request has been counted twice, which only errs on the strict side.
const limiterRedisTimeout = 200 * time.Millisecond

// Allow admits one request of subject for action, or refuses it with the time until a slot frees up. A request whose
// context is done (the client left) is refused and counted nowhere.
func (l *Limiter) Allow(ctx context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration) {
	if ctx.Err() != nil {
		return false, time.Second
	}
	now := l.Clock.Now()
	if l.Redis != nil {
		key := l.NS.RedisKey("rl", action, subject)
		var res []int64
		err := boundedRedis(ctx, limiterRedisTimeout, func(ctx context.Context) error {
			r, err := slidingScript.Run(ctx, l.Redis, []string{key},
				now.UnixMilli(), window.Milliseconds(), limit, ids.NewULID()).Int64Slice()
			if err == nil {
				res = r
			}
			return err
		})
		if err == nil && len(res) == 2 {
			return res[0] == 1, time.Duration(res[1]) * time.Millisecond
		}
		if ctx.Err() != nil {
			return false, time.Second
		}
		l.warn(ctx, action, err)
	}
	w, _ := l.mem.LoadOrStore(action, &memWindow{m: map[string]*memEntry{}})
	return w.(*memWindow).allow(subject, now, FallbackLimit(limit), window)
}

// warnEvery throttles the "Redis unavailable" warning: an outage would otherwise log once per request.
const warnEvery = time.Minute

func (l *Limiter) warn(ctx context.Context, action string, err error) {
	if l.Log == nil || err == nil {
		return
	}
	now := l.Clock.Now().UnixNano()
	last := l.lastWarn.Load()
	if (last != 0 && now-last < int64(warnEvery)) || !l.lastWarn.CompareAndSwap(last, now) {
		return
	}
	l.Log.WarnContext(ctx, "rate limit: redis unavailable, using in-process window", "action", action, "err", err.Error())
}

// FallbackLimit is the per-instance limit while Redis is unavailable: half of limit, at least 1.
func FallbackLimit(limit int64) int64 {
	return max(limit/2, 1)
}

// RetryAfter is the Retry-After header value for a wait: whole seconds, rounded up, at least 1.
func RetryAfter(wait time.Duration) string {
	return strconv.FormatInt(max(int64(math.Ceil(wait.Seconds())), 1), 10)
}

// memWindow is the in-process fallback with the same sliding-window rule. Each entry keeps its own window, so actions
// with different windows share one map safely. Old entries are swept at most once per memWindowSweep, and the map
// holds at most memWindowMax subjects: when it is full, a new subject is refused (stricter on writes) instead of
// letting the map grow during a Redis outage.
type memWindow struct {
	mu        sync.Mutex
	m         map[string]*memEntry
	lastSweep time.Time
}

type memEntry struct {
	ts     []time.Time // admitted times, oldest first
	window time.Duration
}

const (
	memWindowSweep = time.Minute
	memWindowMax   = 100_000
)

func (w *memWindow) allow(key string, now time.Time, limit int64, window time.Duration) (bool, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.Sub(w.lastSweep) >= memWindowSweep {
		w.lastSweep = now
		for k, e := range w.m {
			if len(e.ts) == 0 || !now.Before(e.ts[len(e.ts)-1].Add(e.window)) {
				delete(w.m, k)
			}
		}
	}
	e, known := w.m[key]
	if !known {
		if len(w.m) >= memWindowMax {
			return false, memWindowSweep
		}
		e = &memEntry{}
		w.m[key] = e
	}
	e.window = window
	// Allow reads the clock before it takes the lock, so a request may arrive here with a time before the last one
	// admitted. Use the later time: the list stays ordered (pruning relies on it) and a wait is never longer than
	// the window.
	if n := len(e.ts); n > 0 && now.Before(e.ts[n-1]) {
		now = e.ts[n-1]
	}
	i := 0
	for i < len(e.ts) && !now.Before(e.ts[i].Add(window)) {
		i++
	}
	e.ts = e.ts[i:]
	if int64(len(e.ts)) >= limit {
		return false, max(e.ts[0].Add(window).Sub(now), time.Millisecond)
	}
	e.ts = append(e.ts, now)
	return true, 0
}

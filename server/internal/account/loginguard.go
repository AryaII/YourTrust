package account

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// LoginGuard implements the login lock of PRD 13.3 / E40: after `limit` failed logins on one account the account is
// locked for `lock` and every login attempt answers 429 LOGIN_LOCKED.
//
// Attempts are counted when they start, before the password is checked (Begin), not when they fail: otherwise
// 50 parallel guesses would all pass the "not locked yet" check and all reach the password check. With counting
// first, at most `limit` attempts per window ever reach the password check; a successful login clears the count.
// The counter window is `lock` long from the first attempt, which is how "consecutive" is approximated.
//
// Redis is the shared store (Lua script, atomic). When Redis fails the guard falls back to an in-process store
// with the same rule, so a Redis outage never disables the lock; the price is that each API instance counts on its
// own until Redis is back (architecture 11.3).
type LoginGuard struct {
	Redis *goredis.Client // nil: in-process only
	NS    ns.NS
	Clock clock.Clock
	Log   *slog.Logger

	memOnce sync.Once
	mem     *memGuard
}

// subject is the account key: a hash of the normalised account (email or phone), so Redis keys hold no personal
// data. Unknown accounts are counted the same way, so the lock does not reveal whether an account exists.
func subject(account string) string {
	s := sha256.Sum256([]byte(strings.ToLower(account)))
	return hex.EncodeToString(s[:16])
}

func (g *LoginGuard) keys(sub string) []string {
	return []string{g.NS.RedisKey("rl", "login_lock", sub), g.NS.RedisKey("rl", "login_fail", sub)}
}

func (g *LoginGuard) memory() *memGuard {
	g.memOnce.Do(func() { g.mem = &memGuard{m: map[string]*memEntry{}} })
	return g.mem
}

// beginScript: KEYS[1] lock, KEYS[2] counter; ARGV[1] limit, ARGV[2] lock ms. Returns {n, 0} for the n-th admitted
// attempt, or {0, pttl} when locked. An attempt beyond the limit (while the first ones are still being checked)
// sets the lock itself.
var beginScript = goredis.NewScript(`
local ttl = redis.call('PTTL', KEYS[1])
if ttl > 0 then return {0, ttl} end
local n = redis.call('INCR', KEYS[2])
if n == 1 then redis.call('PEXPIRE', KEYS[2], ARGV[2]) end
if n > tonumber(ARGV[1]) then
  redis.call('SET', KEYS[1], '1', 'PX', ARGV[2])
  redis.call('DEL', KEYS[2])
  return {0, tonumber(ARGV[2])}
end
return {n, 0}
`)

// Begin admits one login attempt. It returns the attempt number n (1..limit), or locked with the time left.
func (g *LoginGuard) Begin(ctx context.Context, account string, limit int64, lock time.Duration) (n int64, retry time.Duration, locked bool) {
	sub := subject(account)
	if g.Redis != nil {
		res, err := beginScript.Run(ctx, g.Redis, g.keys(sub), limit, lock.Milliseconds()).Int64Slice()
		if err == nil && len(res) == 2 {
			if res[0] == 0 {
				return 0, time.Duration(res[1]) * time.Millisecond, true
			}
			return res[0], 0, false
		}
		g.warn(ctx, err)
	}
	return g.memory().begin(sub, g.Clock.Now(), limit, lock)
}

// Failed records that attempt n failed. The limit-th failure locks the account and returns the lock time.
func (g *LoginGuard) Failed(ctx context.Context, account string, n, limit int64, lock time.Duration) (retry time.Duration, locked bool) {
	if n < limit {
		return 0, false
	}
	sub := subject(account)
	if g.Redis != nil {
		k := g.keys(sub)
		_, err := g.Redis.TxPipelined(ctx, func(p goredis.Pipeliner) error {
			p.Set(ctx, k[0], "1", lock)
			p.Del(ctx, k[1])
			return nil
		})
		if err == nil {
			return lock, true
		}
		g.warn(ctx, err)
	}
	g.memory().lock(sub, g.Clock.Now(), lock)
	return lock, true
}

// Succeeded clears the count after a correct password.
func (g *LoginGuard) Succeeded(ctx context.Context, account string) {
	sub := subject(account)
	if g.Redis != nil {
		if err := g.Redis.Del(ctx, g.keys(sub)...).Err(); err != nil {
			g.warn(ctx, err)
		}
	}
	g.memory().reset(sub)
}

func (g *LoginGuard) warn(ctx context.Context, err error) {
	if g.Log != nil && err != nil {
		g.Log.WarnContext(ctx, "login guard: redis unavailable, using in-process counter", "err", err.Error())
	}
}

// memGuard is the in-process fallback with the same rule as beginScript.
type memGuard struct {
	mu sync.Mutex
	m  map[string]*memEntry
}

type memEntry struct {
	n           int64
	windowUntil time.Time
	lockedUntil time.Time
}

const memSweepAt = 10000 // entries; above this, expired entries are dropped on the next call

func (m *memGuard) entry(sub string, now time.Time) *memEntry {
	if len(m.m) >= memSweepAt {
		for k, e := range m.m {
			if !now.Before(e.windowUntil) && !now.Before(e.lockedUntil) {
				delete(m.m, k)
			}
		}
	}
	e, ok := m.m[sub]
	if !ok {
		e = &memEntry{}
		m.m[sub] = e
	}
	return e
}

func (m *memGuard) begin(sub string, now time.Time, limit int64, lock time.Duration) (int64, time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entry(sub, now)
	if now.Before(e.lockedUntil) {
		return 0, e.lockedUntil.Sub(now), true
	}
	if !now.Before(e.windowUntil) {
		e.n, e.windowUntil = 0, now.Add(lock)
	}
	e.n++
	if e.n > limit {
		e.n, e.lockedUntil = 0, now.Add(lock)
		return 0, lock, true
	}
	return e.n, 0, false
}

func (m *memGuard) lock(sub string, now time.Time, lock time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entry(sub, now)
	e.n, e.lockedUntil = 0, now.Add(lock)
}

func (m *memGuard) reset(sub string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, sub)
}

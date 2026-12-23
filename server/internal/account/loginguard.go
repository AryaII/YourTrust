package account

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// LoginLimits are the numbers of the two-level login lock (CI-B-011 (2)), read from config_params before Begin.
type LoginLimits struct {
	Pair    int64         // auth.login_fail_limit: failures of one account from one address that lock that pair
	Account int64         // auth.login_fail_account_limit: failures of one account from all addresses that lock it
	Lock    time.Duration // auth.login_lock_minutes: lock time, and the counting window of both counters
}

// Attempt is one admitted login attempt: the two counter hashes and the attempt's number in each counter.
type Attempt struct {
	pair, acct   string
	nPair, nAcct int64
	inMem        bool // admitted by the in-process store (Redis failed at Begin): Failed and Succeeded touch only that store
}

// LoginGuard implements the two-level login lock (E40 as decided in CI-B-011 (2), owner 2026-12-23):
//
//   - pair level: Pair failures of one account from one client address lock only that (account, address) pair for
//     Lock. An attacker at another address cannot lock the owner out: the attacker locks only its own pair.
//   - account level: Account failures of one account from all addresses within Lock lock the whole account for Lock,
//     so spreading guesses over many addresses still ends.
//
// Every lock answers 429 LOGIN_LOCKED. The caller passes the subject: "user:<id>" when the account exists, so email
// and phone share one counter (E40 "the same account"), and "acct:<identifier>" when it does not, so unknown accounts
// are counted and locked the same way and neither the answer nor the lock reveals whether an account exists. The
// address is the limit key of the client address (clientSubject: IPv4, or the IPv6 /64).
//
// Attempts are counted when they start, before the password is checked (Begin), not when they fail: otherwise 50
// parallel guesses would all pass the "not locked yet" check and all reach the password check. With counting first,
// at most Pair attempts per pair and Account attempts per account per window ever reach the password check. A correct
// password clears the pair counter of its own address and gives back its own unit of the account counter (Succeeded);
// it does not clear what other addresses have used. The counter window is Lock long from the first attempt, which is
// how "consecutive" is approximated. An attempt that ends in a server error (database down) still used one try.
//
// Redis is the shared store (one Lua script, atomic over both levels). When Redis fails the guard falls back to an
// in-process store with the same rule, so a Redis outage never disables the lock; the price is that each API
// instance counts on its own until Redis is back (architecture 11.3).
type LoginGuard struct {
	Redis *goredis.Client // nil: in-process only
	NS    ns.NS
	Clock clock.Clock
	Log   *slog.Logger
	Key   []byte // HMAC key for subjects in Redis keys (an unkeyed hash of a phone number can be brute-forced)

	memOnce sync.Once
	mem     *memGuard
}

// hash is the Redis-key form of a subject: HMAC-SHA256 with Key, first 16 bytes in hex.
func (g *LoginGuard) hash(subject string) string {
	m := hmac.New(sha256.New, g.Key)
	m.Write([]byte(subject))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// hashes returns the pair hash (subject and address) and the account hash (subject only). A NUL byte appears in
// neither part, so two different pairs never hash the same input.
func (g *LoginGuard) hashes(subject, addr string) (pair, acct string) {
	return g.hash(subject + "\x00" + addr), g.hash(subject)
}

// pairKeys and acctKeys are {lock, counter} of each level.
func (g *LoginGuard) pairKeys(h string) []string {
	return []string{g.NS.RedisKey("rl", "login_pair_lock", h), g.NS.RedisKey("rl", "login_pair_fail", h)}
}

func (g *LoginGuard) acctKeys(h string) []string {
	return []string{g.NS.RedisKey("rl", "login_acct_lock", h), g.NS.RedisKey("rl", "login_acct_fail", h)}
}

func (g *LoginGuard) memory() *memGuard {
	g.memOnce.Do(func() { g.mem = &memGuard{m: map[string]*memEntry{}} })
	return g.mem
}

// beginScript: KEYS[1] account lock, KEYS[2] account counter, KEYS[3] pair lock, KEYS[4] pair counter; ARGV[1] pair
// limit, ARGV[2] account limit, ARGV[3] lock ms. Returns {nPair, nAcct} for an admitted attempt, or {0, pttl} when
// locked. An attempt beyond a limit (while earlier ones are still being checked) sets that lock itself; an attempt
// refused at the account level gives back the pair unit it just took.
var beginScript = goredis.NewScript(`
local ttl = redis.call('PTTL', KEYS[1])
if ttl > 0 then return {0, ttl} end
ttl = redis.call('PTTL', KEYS[3])
if ttl > 0 then return {0, ttl} end
local lock = tonumber(ARGV[3])
local np = redis.call('INCR', KEYS[4])
if np == 1 then redis.call('PEXPIRE', KEYS[4], lock) end
if np > tonumber(ARGV[1]) then
  redis.call('SET', KEYS[3], '1', 'PX', lock)
  redis.call('DEL', KEYS[4])
  return {0, lock}
end
local na = redis.call('INCR', KEYS[2])
if na == 1 then redis.call('PEXPIRE', KEYS[2], lock) end
if na > tonumber(ARGV[2]) then
  redis.call('SET', KEYS[1], '1', 'PX', lock)
  redis.call('DEL', KEYS[2])
  redis.call('DECR', KEYS[4])
  return {0, lock}
end
return {np, na}
`)

// succeededScript: KEYS[1] pair lock, KEYS[2] pair counter, KEYS[3] account counter. Clears the pair and gives back
// one unit of the account counter (never below zero; DECR keeps the key's TTL).
var succeededScript = goredis.NewScript(`
redis.call('DEL', KEYS[1], KEYS[2])
local n = tonumber(redis.call('GET', KEYS[3]) or '0')
if n > 0 then redis.call('DECR', KEYS[3]) end
return 1
`)

// Begin admits one login attempt of subject from addr, or answers locked with the time left.
func (g *LoginGuard) Begin(ctx context.Context, subject, addr string, l LoginLimits) (a Attempt, retry time.Duration, locked bool) {
	a.pair, a.acct = g.hashes(subject, addr)
	if g.Redis != nil {
		ak, pk := g.acctKeys(a.acct), g.pairKeys(a.pair)
		res, err := beginScript.Run(ctx, g.Redis, []string{ak[0], ak[1], pk[0], pk[1]},
			l.Pair, l.Account, l.Lock.Milliseconds()).Int64Slice()
		if err == nil && len(res) == 2 {
			if res[0] == 0 {
				return Attempt{}, time.Duration(res[1]) * time.Millisecond, true
			}
			a.nPair, a.nAcct = res[0], res[1]
			return a, 0, false
		}
		g.warn(ctx, err)
	}
	np, na, retry, locked := g.memory().begin(a.pair, a.acct, g.Clock.Now(), l)
	if locked {
		return Attempt{}, retry, true
	}
	a.nPair, a.nAcct, a.inMem = np, na, true
	return a, 0, false
}

// Failed records that attempt a failed. The Pair-th failure of the pair locks the pair, the Account-th failure of
// the account locks the account; either returns the lock time.
func (g *LoginGuard) Failed(ctx context.Context, a Attempt, l LoginLimits) (retry time.Duration, locked bool) {
	var keys [][]string
	var hs []string
	if a.nPair >= l.Pair {
		keys, hs = append(keys, g.pairKeys(a.pair)), append(hs, a.pair)
	}
	if a.nAcct >= l.Account {
		keys, hs = append(keys, g.acctKeys(a.acct)), append(hs, a.acct)
	}
	if len(keys) == 0 {
		return 0, false
	}
	if g.Redis != nil && !a.inMem {
		_, err := g.Redis.TxPipelined(ctx, func(p goredis.Pipeliner) error {
			for _, k := range keys {
				p.Set(ctx, k[0], "1", l.Lock)
				p.Del(ctx, k[1])
			}
			return nil
		})
		if err == nil {
			return l.Lock, true
		}
		g.warn(ctx, err)
	}
	for _, h := range hs {
		g.memory().lock(h, g.Clock.Now(), l.Lock)
	}
	return l.Lock, true
}

// Succeeded clears the pair counter of attempt a after a correct password and gives back a's unit of the account
// counter. Failures from other addresses still count towards the account lock. Only the store that admitted a is
// touched: an attempt counted in process must not take a unit off the Redis account counter (it would be another
// address's failure), and one counted in Redis must not touch this instance's in-process counter. If Redis fails here,
// the unit is not given back (stricter, until the window ends).
func (g *LoginGuard) Succeeded(ctx context.Context, a Attempt) {
	if a.inMem || g.Redis == nil {
		g.memory().succeeded(a.pair, a.acct)
		return
	}
	pk := g.pairKeys(a.pair)
	if err := succeededScript.Run(ctx, g.Redis, []string{pk[0], pk[1], g.acctKeys(a.acct)[1]}).Err(); err != nil {
		g.warn(ctx, err)
	}
}

func (g *LoginGuard) warn(ctx context.Context, err error) {
	if g.Log != nil && err != nil {
		g.Log.WarnContext(ctx, "login guard: redis unavailable, using in-process counter", "err", err.Error())
	}
}

// memGuard is the in-process fallback with the same rule as beginScript; pair and account entries share one map
// (different inputs, so their hashes do not collide). Expired entries are swept at most once per memSweepEvery, and
// the map never holds more than memMax entries: when it is full, a subject it does not know is treated as locked (an
// attacker spraying account names during a Redis outage then blocks new subjects on this instance for a while,
// instead of making every login scan or grow the map).
type memGuard struct {
	mu        sync.Mutex
	m         map[string]*memEntry
	lastSweep time.Time
}

type memEntry struct {
	n           int64
	windowUntil time.Time
	lockedUntil time.Time
}

const (
	memSweepEvery = time.Minute
	memMax        = 100_000
)

func (m *memGuard) sweep(now time.Time) {
	if now.Sub(m.lastSweep) < memSweepEvery {
		return
	}
	m.lastSweep = now
	for k, e := range m.m {
		if !now.Before(e.windowUntil) && !now.Before(e.lockedUntil) {
			delete(m.m, k)
		}
	}
}

// entry returns the entry of h, or nil when the map is full and h is new.
func (m *memGuard) entry(h string) *memEntry {
	e, ok := m.m[h]
	if !ok {
		if len(m.m) >= memMax {
			return nil
		}
		e = &memEntry{}
		m.m[h] = e
	}
	return e
}

// take counts one attempt in e (opening a new window when the old one is over) and returns the new count.
func (e *memEntry) take(now time.Time, lock time.Duration) int64 {
	if !now.Before(e.windowUntil) {
		e.n, e.windowUntil = 0, now.Add(lock)
	}
	e.n++
	return e.n
}

func (m *memGuard) begin(pair, acct string, now time.Time, l LoginLimits) (np, na int64, retry time.Duration, locked bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweep(now)
	ea := m.entry(acct)
	if ea == nil {
		return 0, 0, memSweepEvery, true
	}
	if now.Before(ea.lockedUntil) {
		return 0, 0, ea.lockedUntil.Sub(now), true
	}
	ep := m.entry(pair)
	if ep == nil {
		return 0, 0, memSweepEvery, true
	}
	if now.Before(ep.lockedUntil) {
		return 0, 0, ep.lockedUntil.Sub(now), true
	}
	if np = ep.take(now, l.Lock); np > l.Pair {
		ep.n, ep.lockedUntil = 0, now.Add(l.Lock)
		return 0, 0, l.Lock, true
	}
	if na = ea.take(now, l.Lock); na > l.Account {
		ea.n, ea.lockedUntil = 0, now.Add(l.Lock)
		ep.n--
		return 0, 0, l.Lock, true
	}
	return np, na, 0, false
}

func (m *memGuard) lock(h string, now time.Time, lock time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entry(h); e != nil {
		e.n, e.lockedUntil = 0, now.Add(lock)
	}
}

func (m *memGuard) succeeded(pair, acct string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, pair)
	if e, ok := m.m[acct]; ok && e.n > 0 {
		e.n--
	}
}

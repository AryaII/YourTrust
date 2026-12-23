package account

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// testLimits are the seed values of migrations 0002 and 0006: 5 per pair, 20 per account, 15 minutes.
var testLimits = LoginLimits{Pair: 5, Account: 20, Lock: 15 * time.Minute}

// E40 with the in-process store (Redis down): the 5th failure from one address locks that pair for 15 minutes; the
// lock ends by itself.
func TestFR_AC_1_E40_LoginGuardInProcess(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC))
	g := &LoginGuard{Clock: clk}
	l := testLimits
	const addr = "198.51.100.7"

	for i := int64(1); i <= 4; i++ {
		a, _, locked := g.Begin(ctx, "u@x.cn", addr, l)
		require.False(t, locked)
		require.Equal(t, i, a.nPair)
		_, locked = g.Failed(ctx, a, l)
		require.False(t, locked, "failure %d does not lock", i)
	}
	a, _, locked := g.Begin(ctx, "u@x.cn", addr, l)
	require.False(t, locked)
	retry, locked := g.Failed(ctx, a, l)
	require.True(t, locked, "5th failure locks")
	assert.Equal(t, l.Lock, retry)

	clk.Advance(14 * time.Minute)
	_, retry, locked = g.Begin(ctx, "u@x.cn", addr, l)
	require.True(t, locked)
	assert.Equal(t, time.Minute, retry)
	_, _, locked = g.Begin(ctx, "other@x.cn", addr, l)
	assert.False(t, locked, "other accounts are not affected")

	clk.Advance(time.Minute)
	a, _, locked = g.Begin(ctx, "u@x.cn", addr, l)
	require.False(t, locked, "unlocked after 15 minutes")
	assert.Equal(t, int64(1), a.nPair, "count starts again")

	g.Succeeded(ctx, a)
	a, _, _ = g.Begin(ctx, "u@x.cn", addr, l)
	assert.Equal(t, int64(1), a.nPair, "a success clears the count")
}

// The in-process store is bounded: when full, new subjects are refused (locked) instead of growing the map, and
// expired entries are swept at most once a minute.
func TestFR_AC_1_E40_LoginGuardInProcessBounded(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC))
	g := &LoginGuard{Clock: clk}
	l := testLimits
	_, _, locked := g.Begin(ctx, "first", "a", l) // also sets the sweep time
	require.False(t, locked)
	m := g.memory()
	for i := len(m.m); i < memMax; i++ {
		m.m[strconv.Itoa(i)] = &memEntry{n: 1, windowUntil: clk.Now().Add(l.Lock)}
	}
	_, retry, locked := g.Begin(ctx, "newcomer", "a", l)
	assert.True(t, locked, "full map: unknown subject refused")
	assert.Equal(t, memSweepEvery, retry)
	a, _, locked := g.Begin(ctx, "first", "a", l)
	assert.False(t, locked, "known subjects still work")
	assert.Equal(t, int64(2), a.nPair)

	clk.Advance(l.Lock)
	_, _, locked = g.Begin(ctx, "newcomer", "a", l)
	assert.False(t, locked, "after the window the sweep frees the map")
	assert.Less(t, len(m.m), 10)
}

// Subjects are keyed with HMAC: the same subject under another key gives another Redis key; the pair and the account
// of one subject get different keys.
func TestFR_AC_1_E40_LoginGuardSubjectHMAC(t *testing.T) {
	a := (&LoginGuard{Key: []byte("k1")}).hash("acct:13800000000")
	b := (&LoginGuard{Key: []byte("k2")}).hash("acct:13800000000")
	assert.Len(t, a, 32)
	assert.NotEqual(t, a, b)
	assert.NotContains(t, a, "13800000000")
	pair, acct := (&LoginGuard{Key: []byte("k1")}).hashes("acct:13800000000", "198.51.100.7")
	assert.Equal(t, a, acct)
	assert.NotEqual(t, pair, acct)
}

// 50 parallel attempts on one account from one address: exactly Pair (5) reach the password check.
func TestFR_AC_1_E40_LoginGuardInProcessConcurrent(t *testing.T) {
	g := &LoginGuard{Clock: clock.NewFake(time.Now())}
	var admitted sync.Map
	var wg sync.WaitGroup
	count := 0
	var mu sync.Mutex
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, _, locked := g.Begin(context.Background(), "race@x.cn", "198.51.100.7", testLimits)
			if !locked {
				admitted.Store(a.nPair, true)
				mu.Lock()
				count++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 5, count)
	for i := int64(1); i <= 5; i++ {
		_, ok := admitted.Load(i)
		assert.True(t, ok, "attempt numbers 1..5 each given once")
	}
}

// guardTwoLevel checks the three rules of CI-B-011 (2) against one LoginGuard: in-process in this file, Redis in the
// integration test.
func guardTwoLevel(t *testing.T, g *LoginGuard) {
	t.Helper()
	ctx := context.Background()
	l := testLimits
	fail := func(subject, addr string) (time.Duration, bool) {
		a, retry, locked := g.Begin(ctx, subject, addr, l)
		if locked {
			return retry, true
		}
		return g.Failed(ctx, a, l)
	}

	// (1) an attacker at another address cannot lock the owner out with 5 wrong passwords
	for i := 0; i < 5; i++ {
		fail("user:owner", "203.0.113.66")
	}
	_, _, locked := g.Begin(ctx, "user:owner", "203.0.113.66", l)
	require.True(t, locked, "the attacker's pair is locked")
	a, _, locked := g.Begin(ctx, "user:owner", "198.51.100.7", l)
	require.False(t, locked, "the owner's address is not")
	g.Succeeded(ctx, a)

	// (3) a correct login from an unlocked address clears only its own pair counter
	for i := 0; i < 4; i++ {
		fail("user:owner2", "198.51.100.7")
		fail("user:owner2", "198.51.100.8")
	}
	a, _, locked = g.Begin(ctx, "user:owner2", "198.51.100.7", l)
	require.False(t, locked)
	require.Equal(t, int64(5), a.nPair)
	require.Equal(t, int64(9), a.nAcct, "8 failures and this attempt")
	g.Succeeded(ctx, a)
	a, _, _ = g.Begin(ctx, "user:owner2", "198.51.100.7", l)
	assert.Equal(t, int64(1), a.nPair, "own pair counter cleared")
	assert.Equal(t, int64(9), a.nAcct, "the success gave back its own unit, the 8 failures stay")
	g.Succeeded(ctx, a)
	_, locked = fail("user:owner2", "198.51.100.8")
	assert.True(t, locked, "the other address's pair still had 4: its 5th failure locks it")

	// (2) 20 failures from many addresses lock the whole account, also for an address that never failed
	var retry time.Duration
	for i := 0; i < 20; i++ {
		retry, locked = fail("user:victim", "192.0.2."+strconv.Itoa(i+1))
		require.Equal(t, i == 19, locked, "failure %d", i+1)
	}
	assert.Equal(t, l.Lock, retry)
	_, retry, locked = g.Begin(ctx, "user:victim", "198.51.100.200", l)
	require.True(t, locked, "the account lock holds for every address")
	assert.InDelta(t, float64(l.Lock), float64(retry), float64(time.Second))
	_, _, locked = g.Begin(ctx, "user:other", "192.0.2.1", l)
	assert.False(t, locked, "other accounts are not affected")
}

// TestNfrSec_TwoLevelLoginLockInProcess: CI-B-011 (2) with the in-process store (Redis down). The account lock ends
// after login_lock_minutes.
func TestNfrSec_TwoLevelLoginLockInProcess(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC))
	g := &LoginGuard{Clock: clk, Key: []byte("k")}
	guardTwoLevel(t, g)
	clk.Advance(testLimits.Lock)
	_, _, locked := g.Begin(context.Background(), "user:victim", "198.51.100.200", testLimits)
	assert.False(t, locked, "the account lock ends after login_lock_minutes")
}

// TestNfrSec_TwoLevelLoginLockConcurrent: 50 parallel attempts on one account, each from its own address: exactly
// Account (20) reach the password check, and a later attempt from a new address is refused by the account lock.
func TestNfrSec_TwoLevelLoginLockConcurrent(t *testing.T) {
	concurrentAccountLimit(t, &LoginGuard{Clock: clock.NewFake(time.Now()), Key: []byte("k")})
}

func concurrentAccountLimit(t *testing.T, g *LoginGuard) {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	count := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, locked := g.Begin(context.Background(), "user:x", "192.0.2."+strconv.Itoa(i), testLimits); !locked {
				mu.Lock()
				count++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 20, count)
	_, _, locked := g.Begin(context.Background(), "user:x", "198.51.100.1", testLimits)
	assert.True(t, locked)
}

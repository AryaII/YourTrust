package claim

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestNfrCache_BoundedRedisNeverTimesOutAFinishedCall: a call that has returned is never reported as slow. Before the
// fix, the goroutine cancelled the context the select watched right after sending the result, so when both were
// ready the select picked errRedisSlow at random (run 18343 of 20000 on the first try) and the caller fell back to
// PostgreSQL for no reason.
func TestNfrCache_BoundedRedisNeverTimesOutAFinishedCall(t *testing.T) {
	for i := 0; i < 20000; i++ {
		require.NoError(t, boundedRedis(context.Background(), time.Second, func(context.Context) error { return nil }), "run %d", i)
	}
}

// TestNfrCache_FlightSharesOneCall: 50 concurrent callers of one key share one call and all get its result
// (cache breakdown guard); a later caller, after the call ended, runs a new one.
func TestNfrCache_FlightSharesOneCall(t *testing.T) {
	var g flight[int]
	var calls atomic.Int32
	release := make(chan struct{})
	fn := func() (int, error) {
		calls.Add(1)
		<-release
		return 42, nil
	}
	const n = 50
	var wg sync.WaitGroup
	results := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := g.do(context.Background(), "k", fn)
			require.NoError(t, err)
			results[i] = v
		}(i)
	}
	require.Eventually(t, func() bool { return g.waiting("k") == n-1 }, 5*time.Second, time.Millisecond)
	close(release)
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())
	for _, v := range results {
		require.Equal(t, 42, v)
	}
	require.Zero(t, g.waiting("k"), "the call is gone once it ended")
	v, err := g.do(context.Background(), "k", func() (int, error) { calls.Add(1); return 7, nil })
	require.NoError(t, err)
	require.Equal(t, 7, v)
	require.EqualValues(t, 2, calls.Load())
}

// TestNfrCache_FlightKeysAreIndependent: different keys never share a call.
func TestNfrCache_FlightKeysAreIndependent(t *testing.T) {
	var g flight[string]
	a, err := g.do(context.Background(), "a", func() (string, error) { return "A", nil })
	require.NoError(t, err)
	b, err := g.do(context.Background(), "b", func() (string, error) { return "B", nil })
	require.NoError(t, err)
	require.Equal(t, []string{"A", "B"}, []string{a, b})
}

// TestNfrCache_FlightWaiterLeavesOnContextEnd: a waiter whose request ends stops waiting; the call goes on for the
// leader, and its error is shared too.
func TestNfrCache_FlightWaiterLeavesOnContextEnd(t *testing.T) {
	var g flight[int]
	release := make(chan struct{})
	boom := errors.New("boom")
	leader := make(chan error, 1)
	go func() {
		_, err := g.do(context.Background(), "k", func() (int, error) { <-release; return 0, boom })
		leader <- err
	}()
	require.Eventually(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.calls["k"] != nil
	}, time.Second, time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := g.do(ctx, "k", func() (int, error) { t.Fatal("a waiter never runs fn"); return 0, nil })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	close(release)
	require.ErrorIs(t, <-leader, boom)
}

// TestNfrCache_FlightLeaderLeavesOnContextEnd: the caller that started the call also stops waiting when its own
// request ends (review of NFR-CACHE); the call goes on and a waiter that joined later still gets its result.
func TestNfrCache_FlightLeaderLeavesOnContextEnd(t *testing.T) {
	var g flight[int]
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() {
		_, err := g.do(ctx, "k", func() (int, error) { <-release; return 5, nil })
		leader <- err
	}()
	require.Eventually(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.calls["k"] != nil
	}, time.Second, time.Millisecond)
	waiter := make(chan int, 1)
	go func() {
		v, _ := g.do(context.Background(), "k", func() (int, error) { return 0, nil })
		waiter <- v
	}()
	require.Eventually(t, func() bool { return g.waiting("k") == 1 }, time.Second, time.Millisecond)
	cancel()
	select {
	case err := <-leader:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("the leader waits for the call after its request ended")
	}
	close(release)
	require.Equal(t, 5, <-waiter)
}

// TestNfrCache_BoundedRedisParentCancelled: a caller whose own context ends gets its context error, not
// errRedisSlow, so the log does not blame Redis.
func TestNfrCache_BoundedRedisParentCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := boundedRedis(ctx, time.Second, func(ctx context.Context) error { <-ctx.Done(); time.Sleep(10 * time.Millisecond); return nil })
	require.ErrorIs(t, err, context.Canceled)
}

// TestNfrCache_FlightPanicReleasesWaiters: a panic in the shared call becomes an error for every caller, the first
// one included, instead of a hang or a crash of the process.
func TestNfrCache_FlightPanicReleasesWaiters(t *testing.T) {
	var g flight[int]
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := g.do(context.Background(), "k", func() (int, error) { <-release; panic("load failed") })
		first <- err
	}()
	require.Eventually(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.calls["k"] != nil
	}, time.Second, time.Millisecond)
	waiter := make(chan error, 1)
	go func() {
		_, err := g.do(context.Background(), "k", func() (int, error) { return 0, nil })
		waiter <- err
	}()
	require.Eventually(t, func() bool { return g.waiting("k") == 1 }, time.Second, time.Millisecond)
	close(release)
	select {
	case err := <-waiter:
		require.ErrorContains(t, err, "panic")
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter hangs")
	}
	require.ErrorContains(t, <-first, "panic")
}

// TestNfrCache_JitterWithinTenPercent: TTLs are spread over ±10% (avalanche guard, conventions §9), so entries
// written together do not expire together.
func TestNfrCache_JitterWithinTenPercent(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 1000; i++ {
		d := jitter(pageTTL)
		require.GreaterOrEqual(t, d, pageTTL*9/10)
		require.LessOrEqual(t, d, pageTTL*11/10)
		seen[d] = true
	}
	require.Greater(t, len(seen), 900, "the TTLs differ")
}

// silentRedis returns a client of a server that accepts connections and never answers: a Redis that hangs.
func silentRedis(t *testing.T) *goredis.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c) // read nothing, answer nothing
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	c := goredis.NewClient(&goredis.Options{Addr: ln.Addr().String()}) // go-redis defaults, as platform/redis.New
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestNfrCache_ForgetIsBounded: invalidation against a hanging Redis returns within its bound (500 ms), so a write's
// answer is not held by a slow cache; a nil client is a no-op.
func TestNfrCache_ForgetIsBounded(t *testing.T) {
	require.NoError(t, forgetClaim(context.Background(), nil, "", "01J00000000000000000000000"))
	start := time.Now()
	PageCache{Redis: silentRedis(t)}.Forget(context.Background(), "01J00000000000000000000000")
	require.Less(t, time.Since(start), time.Second)
}

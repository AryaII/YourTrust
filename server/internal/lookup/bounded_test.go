package lookup

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestNfrCache_LookupBoundedRedisNeverTimesOutAFinishedCall: a call that has returned is never reported as slow
// (the select race fixed in module claim's copy, see TestNfrCache_BoundedRedisNeverTimesOutAFinishedCall).
func TestNfrCache_LookupBoundedRedisNeverTimesOutAFinishedCall(t *testing.T) {
	for i := 0; i < 20000; i++ {
		require.NoError(t, boundedRedis(context.Background(), time.Second, func(context.Context) error { return nil }), "run %d", i)
	}
}

// TestNfrCache_E35_LookupSlowRedisFallsBack: a Redis that accepts connections and never answers costs one bounded
// wait (200 ms), and the lookup answers from PostgreSQL inside its own 300 ms budget. Before, the cache call waited
// for go-redis's 3 s read timeout (the client ignores context deadlines), so the lookup answered 503. ForgetURL on the
// same Redis returns within its 500 ms bound.
func TestNfrCache_E35_LookupSlowRedisFallsBack(t *testing.T) {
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
	slow := goredis.NewClient(&goredis.Options{Addr: ln.Addr().String()}) // go-redis defaults, as platform/redis.New
	t.Cleanup(func() { _ = slow.Close() })

	n := mustNorm(t, "https://news.example.com/slow-redis")
	c := summaryOf("说法", false)
	f := &fakeClaims{bound: map[string][]string{n.URLHash: {c.Id}}, claims: map[string]oapi.ClaimSummary{c.Id: c}}
	h := newHarness(t, f, defaultCfg, slow) // lookup timeout 300 ms
	start := time.Now()
	r := decode(t, h.post(body(t, map[string]any{"url": n.URL}), ""))
	require.Less(t, time.Since(start), time.Second)
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)

	start = time.Now()
	require.ErrorIs(t, ForgetURL(context.Background(), slow, "", n.URLHash), errRedisSlow)
	require.Less(t, time.Since(start), time.Second)
}

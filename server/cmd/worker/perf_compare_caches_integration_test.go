//go:build integration

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrPerf_CompareClearsCaches_Integration (CI-B-029 (2)): on the real Redis (with the namespace user's ACL),
// perfClearCaches deletes every route-cache key, more than one SCAN page and UNLINK batch of them, and leaves the hot
// list, revocations and idempotency records. It runs under a sub-prefix of the test namespace of its own, so the
// caches of other tests running at the same time are not touched.
func TestNfrPerf_CompareClearsCaches_Integration(t *testing.T) {
	rdb, base := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR is not set")
	}
	ctx := context.Background()
	id := ids.NewULID()
	sub := "pc" + strings.ToLower(id[len(id)-6:])
	n := ns.NS(sub)
	if base != "" {
		n = ns.NS(string(base) + ":" + sub) // yt:<ns>:<sub>:…, inside the namespace's key prefix
	}
	// (without YT_NS, the sub-prefix alone is the namespace: perfClearCaches refuses only the empty one)
	var caches []string
	for i := range 700 { // 2 100 keys: several SCAN pages and UNLINK batches
		c := fmt.Sprintf("%026d", i)
		caches = append(caches, claim.PageCacheKey(n, c), claim.CountsKey(n, c), lookup.CacheKey(n, c))
	}
	caches = append(caches, claim.PageGenKey(n, "g"), lookup.GenKey(n, "g"), n.RedisKey("rl", "comment", "u1"))
	kept := []string{claim.HotKey(n), n.RedisKey("jwt", "revoked", "j1"), n.RedisKey("idem", "castVote", "k1")}
	pipe := rdb.Pipeline()
	for _, k := range append(append([]string{}, caches...), kept...) {
		pipe.Set(ctx, k, "x", 10*time.Minute)
	}
	_, err := pipe.Exec(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rdb.Del(context.Background(), append(append([]string{}, caches...), kept...)...).Err() })

	deleted, err := perfClearCaches(ctx, rdb, n)
	require.NoError(t, err)
	assert.Equal(t, len(caches), deleted)
	left, err := rdb.Exists(ctx, caches...).Result()
	require.NoError(t, err)
	assert.Zero(t, left, "every route cache is gone")
	stay, err := rdb.Exists(ctx, kept...).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(len(kept)), stay, "the hot list, revocations and idempotency records stay")

	again, err := perfClearCaches(ctx, rdb, n)
	require.NoError(t, err)
	assert.Zero(t, again, "a second clear finds nothing")
}

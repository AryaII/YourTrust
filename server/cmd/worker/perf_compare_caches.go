package main

// Agent D (a3): `perf-compare` without the order bias (CI-B-029 (2)). a2's control of 2026-12-29: with the same
// commit on both sides the second build of each round was 21 % faster at P50, because the 60 s page and count caches
// that the first build had filled were still warm. Two changes take that away:
//
//  1. before every server start the tool deletes the Redis entries the measured routes fill, in this namespace only,
//     by the key patterns of the modules that own them (perfCachePatterns), so every run starts cold and its warm-up
//     fills the caches for itself;
//  2. the order alternates by round (before, after; then after, before; …), so what clearing cannot reach (the
//     PostgreSQL buffer cache, the page cache of the OS) does not favour one side every time.

import (
	"context"
	"errors"
	"fmt"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// perfCachePatterns are the key patterns cleared before each server start, built with the owning modules' own key
// functions (their READMEs name the keys):
//   - claim: the page `claim:<id>`, its generation `claim:gen:<id>`, the counts `claim:cnt:<id>` (60 s, 1 h, 60 s);
//   - lookup: the bound ids `lookup:<url_hash>` and their generation `lookup:gen:<url_hash>` (10 min, 1 h);
//   - the rate-limit windows `rl:*` (module claim's limiter and the login guard): a write mix of the first build would
//     otherwise use up the second build's window and turn its writes into 429s.
//
// Kept on purpose: the hot list's ZSET `hot:claims` (the list itself, not a cache of it: only the worker's job
// rebuilds it, and no worker runs during a comparison), `jwt:revoked` and `idem:*` (state, and each request uses a
// key of its own).
func perfCachePatterns(n ns.NS) []string {
	return []string{claim.PageCacheKey(n, "*"), lookup.CacheKey(n, "*"), n.RedisKey("rl", "*")}
}

// perfClearCaches deletes the keys of perfCachePatterns(n) with SCAN and UNLINK (never KEYS, never FLUSHDB) and
// returns how many it deleted. A failure is returned: a comparison that cannot start cold is refused, not measured.
//
// It refuses without a namespace: then the patterns are `yt:claim:*`, `yt:lookup:*` and `yt:rl:*`, which would also
// match every key of a namespace that happens to be called claim, lookup or rl on the same Redis.
func perfClearCaches(ctx context.Context, rdb *goredis.Client, n ns.NS) (int, error) {
	if n == "" {
		return 0, errPerfNoNamespace
	}
	deleted := 0
	for _, pattern := range perfCachePatterns(n) {
		iter := rdb.Scan(ctx, 0, pattern, 1000).Iterator()
		batch := make([]string, 0, 500)
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			k, err := rdb.Unlink(ctx, batch...).Result()
			deleted += int(k)
			batch = batch[:0]
			return err
		}
		for iter.Next(ctx) {
			if batch = append(batch, iter.Val()); len(batch) == cap(batch) {
				if err := flush(); err != nil {
					return deleted, fmt.Errorf("clear the caches (%s): %w", pattern, err)
				}
			}
		}
		if err := iter.Err(); err != nil {
			return deleted, fmt.Errorf("clear the caches (%s): %w", pattern, err)
		}
		if err := flush(); err != nil {
			return deleted, fmt.Errorf("clear the caches (%s): %w", pattern, err)
		}
	}
	return deleted, nil
}

// errPerfNoNamespace: perf-compare clears caches by namespace prefix and so needs YT_NS.
var errPerfNoNamespace = errors.New("YT_NS is empty: perf-compare clears this namespace's route caches by prefix and runs only in a namespace (make ns-create)")

// perfSideOrder is the order of the two builds in round run (1-based): before first in odd rounds, after first in
// even ones.
func perfSideOrder(run int) []string {
	if run%2 == 0 {
		return []string{"after", "before"}
	}
	return []string{"before", "after"}
}

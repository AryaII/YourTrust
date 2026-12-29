package main

import (
	"context"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// perfPatternHits reports whether any of patterns matches key (Redis globs of these shapes match like path.Match:
// no '/' in the keys).
func perfPatternHits(patterns []string, key string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, key); ok {
			return true
		}
	}
	return false
}

// TestNfrPerf_CompareClearsOnlyRouteCaches (CI-B-029 (2)): the patterns cleared before each server start match the
// page, generation and count entries of module claim, the bound-id entries of module lookup and the rate-limit
// windows, built by those modules' own key functions; and never the hot list's ZSET (no worker rebuilds it during a
// comparison), a token revocation, an idempotency record, or any key of another namespace.
func TestNfrPerf_CompareClearsOnlyRouteCaches(t *testing.T) {
	const id, hash = "01JFAKECLAIM0000000000000A", "3f1c"
	for _, n := range []ns.NS{"a3", ""} {
		p := perfCachePatterns(n)
		for _, k := range []string{
			claim.PageCacheKey(n, id), claim.PageGenKey(n, id), claim.CountsKey(n, id),
			lookup.CacheKey(n, hash), lookup.GenKey(n, hash),
			n.RedisKey("rl", "comment", "u1"), n.RedisKey("rl", "login_acct_fail", "h"),
		} {
			assert.True(t, perfPatternHits(p, k), "ns %q: %s is a route cache and must be cleared", n, k)
		}
		for _, k := range []string{
			claim.HotKey(n), n.RedisKey("jwt", "revoked", "j1"), n.RedisKey("idem", "castVote", "k1"),
		} {
			assert.False(t, perfPatternHits(p, k), "ns %q: %s is not a cache and must stay", n, k)
		}
	}
	// without a namespace the patterns would cover a namespace called claim, lookup or rl: refused before any SCAN
	for _, name := range []ns.NS{"claim", "lookup", "rl"} {
		assert.True(t, perfPatternHits(perfCachePatterns(""), name.RedisKey("idem", "x", "k")), "why the empty namespace is refused: %s", name)
	}
	_, err := perfClearCaches(context.Background(), nil, "")
	assert.ErrorIs(t, err, errPerfNoNamespace)
	other := ns.NS("a1")
	for _, k := range []string{claim.PageCacheKey(other, id), lookup.CacheKey(other, hash), other.RedisKey("rl", "x")} {
		assert.False(t, perfPatternHits(perfCachePatterns("a3"), k), "%s belongs to another namespace", k)
	}
}

// TestNfrPerf_CompareAlternatesOrder (CI-B-029 (2)): before goes first in odd rounds and after in even ones, so over
// an even number of rounds each build goes first equally often; each round runs both.
func TestNfrPerf_CompareAlternatesOrder(t *testing.T) {
	first := map[string]int{}
	for run := 1; run <= 4; run++ {
		o := perfSideOrder(run)
		assert.ElementsMatch(t, []string{"before", "after"}, o)
		first[o[0]]++
	}
	assert.Equal(t, map[string]int{"before": 2, "after": 2}, first)
	assert.Equal(t, []string{"before", "after"}, perfSideOrder(1))
	assert.Equal(t, []string{"after", "before"}, perfSideOrder(2))
}

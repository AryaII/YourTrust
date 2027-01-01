//go:build integration

package lookup

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_PL_1_SimilarCache_Integration (S1 rerun 2027-01-01): the second lookup of the same page reads its
// candidates from Redis, not from PostgreSQL's similar query; the claims are read again by id, so the order stays the
// cached one, a claim folded since is left out (E26), and fresh counters show. The entry holds ids, scores and bases
// only (no title or snippet text, spec 13.1) and lives about 60 s. ForgetSimilar (a new claim) makes it a miss.
func TestFR_PL_1_SimilarCache_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	ctx := context.Background()
	a, b, c := summaryOf("网传甲地自来水价格明天起上涨三成", false), summaryOf("网传乙地自来水价格明天起上涨三成", false),
		summaryOf("网传丙地自来水价格明天起上涨三成", false)
	f := &fakeClaims{
		claims: map[string]oapi.ClaimSummary{a.Id: a, b.Id: b, c.Id: c},
		// best first; Summaries (by id) would give them in map order, the cache keeps this one
		similar: []Candidate{{Claim: c, Similarity: 0.7, Basis: BasisTitle}, {Claim: a, Similarity: 0.6, Basis: BasisSnippet},
			{Claim: b, Similarity: 0.5, Basis: BasisTitle}},
	}
	s := &Service{Claims: f, Redis: rdb, NS: n, SimilarGate: NewSimilarGate(MaxSimilarQueries)}
	in := Input{Title: "网传某地自来水价格明天起上涨三成 - 晚报", Snippet: "据称自来水价格明天起上涨三成，记者核实中。"}

	first, err := s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, 1, f.similarN)
	key := SimilarKey(n, similarKeyOf(SimilarQuery{TitleChunks: f.lastQ.TitleChunks, SnippetChunks: f.lastQ.SnippetChunks,
		Threshold: defaultCfg.Threshold, Limit: defaultCfg.MaxCandidates}))
	raw, err := rdb.Get(ctx, key).Result()
	require.NoError(t, err, "the answer is cached")
	for _, text := range append(append([]string{}, f.lastQ.TitleChunks...), f.lastQ.SnippetChunks...) {
		require.NotContains(t, raw, text, "no page text in Redis")
	}
	require.NotContains(t, raw, "自来水", "no claim title either: only ids, scores and bases")
	ttl, err := rdb.TTL(ctx, key).Result()
	require.NoError(t, err)
	require.True(t, ttl > 50*time.Second && ttl <= 66*time.Second, "TTL %v", ttl)

	a.VoteCount = 7 // a counter changed since
	f.claims[a.Id] = a
	second, err := s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, 1, f.similarN, "the second lookup did not run the similar query")
	require.Equal(t, candIDs(first.Candidates), candIDs(second.Candidates), "cached order")
	require.Equal(t, []oapi.LookupCandidateBasis{"title", "snippet", "title"}, bases(second.Candidates))
	require.InDelta(t, 0.6, second.Candidates[1].Similarity, 1e-6)
	require.Equal(t, 7, second.Candidates[1].Claim.VoteCount, "the claims are read again: fresh counters")

	folded := c
	folded.Status = oapi.ClaimSummaryStatusFolded
	f.claims[c.Id] = folded
	third, err := s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, []string{a.Id, b.Id}, candIDs(third.Candidates), "a claim folded since is left out (E26)")
	require.Equal(t, []int{1, 2}, ranks(third.Candidates))
	require.Equal(t, 1, f.similarN)

	require.NoError(t, ForgetSimilar(ctx, rdb, n))
	_, err = s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, 2, f.similarN, "after ForgetSimilar the next lookup runs the query again")
	_, err = s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, 2, f.similarN, "and caches under the new generation")

	other := defaultCfg
	other.Threshold = 0.4
	_, err = s.Lookup(ctx, other, in)
	require.NoError(t, err)
	require.Equal(t, 3, f.similarN, "another threshold is another entry")

	f.similar = nil // an empty answer is cached too (same TTL)
	empty := Input{Title: "一则与任何说法都无关的页面标题"}
	r, err := s.Lookup(ctx, defaultCfg, empty)
	require.NoError(t, err)
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
	r, err = s.Lookup(ctx, defaultCfg, empty)
	require.NoError(t, err)
	require.Equal(t, oapi.LookupResponseResultTypeNone, r.ResultType)
	require.Equal(t, 4, f.similarN)
}

// racingSimilar lets a writer commit a claim and call ForgetSimilar after the similar query read PostgreSQL but before
// the lookup stores the answer.
type racingSimilar struct {
	fakeClaims
	onRead func()
}

func (r *racingSimilar) Similar(ctx context.Context, q SimilarQuery) ([]Candidate, error) {
	c, err := r.fakeClaims.Similar(ctx, q)
	if r.onRead != nil {
		r.onRead()
		r.onRead = nil
	}
	return c, err
}

// TestFR_PL_1_SimilarCacheRaceKeepsNewClaim_Integration: a lookup that ran the similar query before a new claim
// committed does not store its answer after the writer's ForgetSimilar (generation check), so the next lookup runs
// the query again and finds the new claim.
func TestFR_PL_1_SimilarCacheRaceKeepsNewClaim_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	ctx := context.Background()
	old, added := summaryOf("网传某地地铁将在下个月全面停运", false), summaryOf("网传此地地铁将在下个月全面停运", false)
	f := &racingSimilar{fakeClaims: fakeClaims{
		claims:  map[string]oapi.ClaimSummary{old.Id: old, added.Id: added},
		similar: []Candidate{{Claim: old, Similarity: 0.6, Basis: BasisTitle}},
	}}
	s := &Service{Claims: f, Redis: rdb, NS: n}
	in := Input{Title: "网传此地地铁将在下个月全面停运"}
	f.onRead = func() {
		f.similar = []Candidate{{Claim: added, Similarity: 1, Basis: BasisTitle}, {Claim: old, Similarity: 0.6, Basis: BasisTitle}}
		require.NoError(t, ForgetSimilar(ctx, rdb, n))
	}
	r, err := s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, []string{old.Id}, candIDs(r.Candidates), "this lookup answers with what it read")
	r, err = s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	require.Equal(t, []string{added.Id, old.Id}, candIDs(r.Candidates), "the stale answer was not stored")
	require.Equal(t, 2, f.similarN)
	ttl, err := rdb.TTL(ctx, SimilarGenKey(n)).Result()
	require.NoError(t, err)
	require.True(t, ttl > 0 && ttl <= GenTTL, "the generation key has a TTL (%v)", ttl)
}

// TestFR_PL_1_SimilarCacheRedisDown_Integration: with Redis unreachable the similar step reads PostgreSQL every time
// and the lookup answers (the cache is an accelerator, AGENTS.md §8).
func TestFR_PL_1_SimilarCacheRedisDown_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	a := summaryOf("网传某地高考相关政策今年起全部取消", false)
	f := &fakeClaims{claims: map[string]oapi.ClaimSummary{a.Id: a}, similar: []Candidate{{Claim: a, Similarity: 0.6, Basis: BasisTitle}}}
	require.NoError(t, rdb.Close())
	s := &Service{Claims: f, Redis: rdb, NS: n}
	for range 2 {
		r, err := s.Lookup(context.Background(), defaultCfg, Input{Title: "网传某地高考相关政策今年起全部取消"})
		require.NoError(t, err)
		require.Equal(t, []string{a.Id}, candIDs(r.Candidates))
	}
	require.Equal(t, 2, f.similarN)
}

func candIDs(cs []oapi.LookupCandidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Claim.Id
	}
	return out
}

func bases(cs []oapi.LookupCandidate) []oapi.LookupCandidateBasis {
	out := make([]oapi.LookupCandidateBasis, len(cs))
	for i, c := range cs {
		out[i] = c.Basis
	}
	return out
}

func ranks(cs []oapi.LookupCandidate) []int {
	out := make([]int, len(cs))
	for i, c := range cs {
		out[i] = c.Rank
	}
	return out
}

//go:build integration

package lookup

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// racingClaims returns the bindings as they were before a write, and lets the writer commit and call ForgetURL
// after that read but before the lookup writes its result back: the cache-aside race of the review of PR FR-PL-1.
type racingClaims struct {
	fakeClaims
	onRead func()
}

func (r *racingClaims) BoundClaimIDs(ctx context.Context, urlHash string) ([]string, error) {
	ids, err := r.fakeClaims.BoundClaimIDs(ctx, urlHash)
	if r.onRead != nil {
		r.onRead()
		r.onRead = nil
	}
	return ids, err
}

// TestFR_PL_1_CacheRaceKeepsNewBinding_Integration: a lookup that read the old binding list before a binding
// committed does not put it back after the writer's ForgetURL (generation check), so the next lookup reads the new
// binding from PostgreSQL. Without a concurrent writer the list is cached, and a later ForgetURL removes it.
func TestFR_PL_1_CacheRaceKeepsNewBinding_Integration(t *testing.T) {
	rdb, n := testenv.Redis(t)
	ctx := context.Background()
	h := mustNorm(t, "https://news.example.com/race/"+ids.NewULID())
	old, added := summaryOf("旧说法", false), summaryOf("新说法", false)
	f := &racingClaims{fakeClaims: fakeClaims{
		bound:  map[string][]string{h.URLHash: {old.Id}},
		claims: map[string]oapi.ClaimSummary{old.Id: old, added.Id: added},
	}}
	s := &Service{Claims: f, Redis: rdb, NS: n}
	f.onRead = func() { // the writer commits a second binding and invalidates, between the read and the write-back
		f.bound[h.URLHash] = []string{old.Id, added.Id}
		require.NoError(t, ForgetURL(ctx, rdb, n, h.URLHash))
	}
	got, err := s.boundIDs(ctx, h.URLHash)
	require.NoError(t, err)
	require.Equal(t, []string{old.Id}, got, "this lookup answers with what it read")
	exists, err := rdb.Exists(ctx, CacheKey(n, h.URLHash)).Result()
	require.NoError(t, err)
	require.Zero(t, exists, "the stale list was not written back")
	ttl, err := rdb.TTL(ctx, GenKey(n, h.URLHash)).Result()
	require.NoError(t, err)
	require.True(t, ttl > 0 && ttl <= GenTTL, "the generation key has a TTL (%v)", ttl)

	got, err = s.boundIDs(ctx, h.URLHash)
	require.NoError(t, err)
	require.Equal(t, []string{old.Id, added.Id}, got, "the next lookup reads PostgreSQL and sees the new binding")
	require.Equal(t, 2, f.boundN)
	got, err = s.boundIDs(ctx, h.URLHash)
	require.NoError(t, err)
	require.Equal(t, []string{old.Id, added.Id}, got)
	require.Equal(t, 2, f.boundN, "cached after a quiet read")
	ttl, err = rdb.TTL(ctx, CacheKey(n, h.URLHash)).Result()
	require.NoError(t, err)
	require.True(t, ttl > 530*time.Second && ttl <= 660*time.Second, "hit TTL %v", ttl)

	require.NoError(t, ForgetURL(ctx, rdb, n, h.URLHash))
	exists, err = rdb.Exists(ctx, CacheKey(n, h.URLHash)).Result()
	require.NoError(t, err)
	require.Zero(t, exists)
}

//go:build integration

package claim

import (
	"context"
	"fmt"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// A run over the claims of one event (the hot-score-updater) leaves the ZSET alone, or raises a listed claim's score
// in place, only when the set of the top hot.top_n cannot have changed; the ZSET is then the list a rebuild writes.
// Every step below ends with the same check: the ZSET holds exactly the ids and scores of PostgreSQL's top hot.top_n.

// requireZSetIsTop compares the ZSET with the top hot.top_n of PostgreSQL as id → score (the order of equal scores is
// the rebuild's, HotKey, and other packages' rows may tie with ours).
func (e *hotEnv) requireZSetIsTop(cfg HotConfig, step string) {
	e.t.Helper()
	ctx := context.Background()
	zs, err := e.rdb.ZRevRangeWithScores(ctx, HotKey(e.n), 0, -1).Result()
	require.NoError(e.t, err, step)
	top, err := claimdb.New(e.pool).HotClaims(ctx, claimdb.HotClaimsParams{Off: 0, Lim: int32(cfg.TopN)}) //nolint:gosec // ≤ 1000
	require.NoError(e.t, err, step)
	got := make(map[string]float64, len(zs))
	for _, z := range zs {
		got[z.Member.(string)] = z.Score
	}
	want := make(map[string]float64, len(top))
	for _, r := range top {
		want[r.ID] = r.HotScore
	}
	require.Equal(e.t, want, got, step+": the ZSET is the top hot.top_n of PostgreSQL")
}

// recomputeCounted runs Recompute over ids and returns the run and the statements it sent.
func (e *hotEnv) recomputeCounted(ids ...string) (HotRun, int64) {
	e.t.Helper()
	ctx, st := db.WithStats(context.Background())
	run, err := e.job.Recompute(ctx, ids)
	require.NoError(e.t, err)
	return run, st.Queries()
}

// TestFR_CL_1_EventRunPatchesTheList_Integration: which event runs keep the ZSET, which raise a score in place, and
// which still rebuild it; and that each of them leaves the list a rebuild would write.
func TestFR_CL_1_EventRunPatchesTheList_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	if e.rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	cfg, err := LoadHotConfig(ctx, e.job.Params)
	require.NoError(t, err)
	now := e.clk.Now()

	// A full list of our own: hot.top_n claims with 50 new comments each (weight 2, score 100), above what other tests
	// leave in the shared database (at most 99 on the dev database of 2027-01-02).
	base := make([]string, cfg.TopN)
	for i := range base {
		base[i] = e.claim(now.Add(-time.Duration(cfg.TopN-i) * time.Minute))
		e.comments(base[i], 50, "visible", now)
	}
	run, n := e.recomputeCounted(base...)
	require.False(t, run.Kept, "the first run of the process rebuilds")
	require.True(t, run.Redis)
	require.Equal(t, cfg.TopN, run.Listed)
	e.requireZSetIsTop(cfg, "rebuild")

	// 1. A claim outside the list that stays below the lowest member: the ZSET is kept, one statement fewer (HotClaims).
	out := e.claim(now.Add(-2 * time.Hour))
	e.votes(out, "like", 1, now, now) // score 1 < 100
	run, n = e.recomputeCounted(out)
	require.True(t, run.Kept, "below the lowest member of a full list")
	require.False(t, run.Redis)
	require.Equal(t, 1, run.Updated)
	keptStatements := n
	e.requireZSetIsTop(cfg, "kept")

	// 2. A listed claim whose score goes up: raised in place.
	hot := base[0]
	e.comments(hot, 50, "visible", now)
	run, n = e.recomputeCounted(hot)
	require.True(t, run.Kept)
	require.True(t, run.Redis, "ZADD XX of the raised member")
	require.Equal(t, keptStatements, n, "a raise sends no statement more")
	score, err := e.rdb.ZScore(ctx, HotKey(e.n), hot).Result()
	require.NoError(t, err)
	require.InDelta(t, 200.0, score, 1e-9, "100 comments × 2")
	e.requireZSetIsTop(cfg, "raised")

	// 3. A redelivered event: nothing changed, the ZSET is kept.
	run, _ = e.recomputeCounted(hot)
	require.True(t, run.Kept)
	require.False(t, run.Redis)
	require.Zero(t, run.Updated)
	e.requireZSetIsTop(cfg, "redelivered")

	// 4. The outside claim rises to the lowest member or above: rebuilt, and it enters.
	e.comments(out, 100, "visible", now)
	run, n = e.recomputeCounted(out)
	require.False(t, run.Kept, "may enter the list")
	require.True(t, run.Redis)
	require.Equal(t, 1, run.Updated)
	require.Equal(t, keptStatements+1, n, "the rebuild reads the top with HotClaims; the kept run did not")
	e.requireZSetIsTop(cfg, "entered")
	_, err = e.rdb.ZScore(ctx, HotKey(e.n), out).Result()
	require.NoError(t, err, "out is listed now")

	// 5. A listed claim whose score goes down (its comments folded): rebuilt, another claim may take its place.
	e.exec(`UPDATE comments SET status = 'folded' WHERE claim_id = $1`, hot)
	run, _ = e.recomputeCounted(hot)
	require.False(t, run.Kept, "a lower score may let the next claim in")
	e.requireZSetIsTop(cfg, "lowered")

	// 6. A listed claim folded (claim.folded touches it): rebuilt, it leaves.
	e.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, out)
	run, _ = e.recomputeCounted(out)
	require.False(t, run.Kept, "a folded member leaves")
	e.requireZSetIsTop(cfg, "folded")
	_, err = e.rdb.ZScore(ctx, HotKey(e.n), out).Result()
	require.ErrorIs(t, err, goredis.Nil)

	// 7. A folded claim outside the list restored (claim.restored) with a score above the lowest member: rebuilt.
	e.exec(`UPDATE claims SET status = 'normal' WHERE id = $1`, out)
	run, _ = e.recomputeCounted(out)
	require.False(t, run.Kept, "a restored claim may enter")
	e.requireZSetIsTop(cfg, "restored")

	// 8. The ZSET gone from Redis (a restart, an eviction): not full, rebuilt.
	require.NoError(t, e.rdb.Del(ctx, HotKey(e.n)).Err())
	e.votes(base[1], "like", 1, now, now)
	run, _ = e.recomputeCounted(base[1])
	require.False(t, run.Kept, "an empty ZSET is not a full list")
	e.requireZSetIsTop(cfg, "lost")

	// 9. After a failed ZSET write the process no longer knows the ZSET is exact: the next event run rebuilds.
	hotRecomputeMu.Lock()
	hotZSetExact[HotKey(e.n)] = false
	hotRecomputeMu.Unlock()
	run, _ = e.recomputeCounted(base[2])
	require.False(t, run.Kept, "not known to be exact")
	run, _ = e.recomputeCounted(base[2])
	require.True(t, run.Kept, "exact again after the rebuild")
	e.requireZSetIsTop(cfg, "after a failed write")

	// 10. Redis down during an event run that changed a row: nothing written to Redis, the flag is cleared, and the
	// next run with Redis back rebuilds (a failed raise or rebuild, or an UPDATE batch of the minute job that failed,
	// all leave the flag false).
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	deadJob := *e.job
	deadJob.Redis = dead
	e.comments(base[3], 1, "visible", now)
	run, err = deadJob.Recompute(ctx, []string{base[3]})
	require.NoError(t, err, "a Redis failure is not an error (E35)")
	require.False(t, run.Redis)
	hotRecomputeMu.Lock()
	exact := hotZSetExact[HotKey(e.n)]
	hotRecomputeMu.Unlock()
	require.False(t, exact, "not known to be exact after a run that changed PostgreSQL and could not write Redis")
	e.comments(base[3], 1, "visible", now)
	run, _ = e.recomputeCounted(base[3])
	require.False(t, run.Kept, "rebuilt once Redis is back")
	e.requireZSetIsTop(cfg, "after Redis was down")

	// 11. More members than hot.top_n (hot.top_n lowered since the last rebuild): rebuilt to hot.top_n members.
	require.NoError(t, e.rdb.ZAdd(ctx, HotKey(e.n), goredis.Z{Score: 1e9, Member: "01ZZZZZZZZZZZZZZZZZZZZZZZZ"}).Err())
	run, _ = e.recomputeCounted(base[2])
	require.False(t, run.Kept, "a list longer than hot.top_n is not the list a rebuild writes")
	e.requireZSetIsTop(cfg, "longer than hot.top_n")
}

// TestFR_CL_1_EventRunFloorZeroRebuilds_Integration: with a full list whose lowest member scores 0, a claim created
// since the last rebuild (score 0, no event of this group) would enter on a rebuild, so listPatch never keeps such a
// list, even for a listed claim whose score only goes up. The ZSET is written by hand (the shared database holds more
// than hot.top_n claims above 0, so a real list at 0 cannot be built there) and removed afterwards.
func TestFR_CL_1_EventRunFloorZeroRebuilds_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	if e.rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	cfg, err := LoadHotConfig(ctx, e.job.Params)
	require.NoError(t, err)
	key := HotKey(e.n)
	t.Cleanup(func() {
		hotRecomputeMu.Lock()
		hotZSetExact[key] = false // the next run of another test rebuilds the hand-written list
		hotRecomputeMu.Unlock()
		_ = e.rdb.Del(context.Background(), key).Err()
	})
	members := make([]goredis.Z, cfg.TopN)
	for i := range members {
		members[i] = goredis.Z{Score: 0, Member: fmt.Sprintf("01FLOORZERO%015d", i)}
	}
	members[0].Score = 5
	require.NoError(t, e.rdb.Del(ctx, key).Err())
	require.NoError(t, e.rdb.ZAdd(ctx, key, members...).Err())

	listed := members[0].Member.(string)
	_, ok := e.job.listPatch(ctx, cfg, []hotTouched{{id: listed, normal: true, score: 7}})
	require.False(t, ok, "lowest member at 0: a new claim may enter, rebuild")

	for i := 1; i < cfg.TopN; i++ {
		members[i].Score = 1
	}
	require.NoError(t, e.rdb.ZAdd(ctx, key, members[1:]...).Err())
	raise, ok := e.job.listPatch(ctx, cfg, []hotTouched{{id: listed, normal: true, score: 7}})
	require.True(t, ok, "lowest member above 0: the raise is exact")
	require.Equal(t, []goredis.Z{{Score: 7, Member: listed}}, raise)
}

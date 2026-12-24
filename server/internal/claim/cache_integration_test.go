//go:build integration

package claim

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// hookVotes is the production vote reader with a hook that runs inside the page load (between the claim read and the
// write-back), to hold the load or to let a writer commit in the middle of it.
type hookVotes struct {
	votesAdapter
	onStats func()
}

func (v *hookVotes) Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error) {
	if v.onStats != nil {
		v.onStats()
	}
	return v.votesAdapter.Stats(ctx, tx, claimID)
}

// cacheEnv is a claim Service on PostgreSQL and the test namespace's Redis (the tests skip without Redis, except
// those that bring their own client).
type cacheEnv struct {
	t     *testing.T
	pool  *pgxpool.Pool
	rdb   *goredis.Client
	ns    ns.NS
	votes *hookVotes
	svc   *Service
}

func newCacheEnv(t *testing.T, rdb *goredis.Client) *cacheEnv {
	t.Helper()
	pool := testenv.PG(t)
	testRdb, n := testenv.Redis(t)
	if rdb == nil {
		if testRdb == nil {
			t.Skip("needs YT_TEST_REDIS_ADDR")
		}
		rdb = testRdb
	}
	votes := &hookVotes{}
	svc := NewService(Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}, Log: logging.NewTo(io.Discard, "api-server", "error"),
		Users: account.Directory{}, Votes: votes,
	})
	return &cacheEnv{t: t, pool: pool, rdb: rdb, ns: n, votes: votes, svc: svc}
}

func (e *cacheEnv) claim(folded bool) (claimID, creatorID string) {
	creator := testenv.NewUser(e.t, e.pool, "human")
	return testenv.NewClaim(e.t, e.pool, creator, folded).ID, creator
}

func (e *cacheEnv) like(claimID string) {
	_, err := e.pool.Exec(context.Background(), `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'like', 'like')`,
		ids.NewULID(), claimID, testenv.NewUser(e.t, e.pool, "human"))
	require.NoError(e.t, err)
}

func (e *cacheEnv) ttl(claimID string) time.Duration {
	d, err := e.rdb.PTTL(context.Background(), PageCacheKey(e.ns, claimID)).Result()
	require.NoError(e.t, err)
	return d
}

var guest = Viewer{}

// TestNfrCache_GuestHitNeedsNoPostgreSQL_Integration: the first read of a page loads it from PostgreSQL and caches
// it for 60 s ±10%; the next read is a hit with the same page and no PostgreSQL read.
func TestNfrCache_GuestHitNeedsNoPostgreSQL_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, creator := e.claim(false)
	e.like(c)
	ctx := context.Background()

	d1, err := e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Equal(t, CacheStats{Misses: 1, Loads: 1}, e.svc.PageStats())
	ttl := e.ttl(c)
	require.True(t, ttl >= 54*time.Second && ttl <= 66*time.Second, "TTL %v is 60 s ±10%%", ttl)

	d2, err := e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Equal(t, CacheStats{Hits: 1, Misses: 1, Loads: 1}, e.svc.PageStats())
	require.Equal(t, d1, d2)
	require.Equal(t, 1, d2.Claim.VoteCount)
	require.Equal(t, creator, d2.Creator.Id)
	require.Nil(t, d2.Stats)
	require.Nil(t, d2.MyVotes)

	// The viewer's own part is not cached: the creator, from the same entry, gets the stats and their votes.
	d3, err := e.svc.Detail(ctx, Viewer{LoggedIn: true, UserID: creator, Kind: "human"}, c)
	require.NoError(t, err)
	require.Equal(t, int64(2), e.svc.PageStats().Hits)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, ParticipantCount: 1}), d3.Stats)
	require.Equal(t, wantVotes(oapi.MyVotes{}), d3.MyVotes)
	require.Equal(t, []string{ActionVote, ActionComment, ActionAddEvidence, ActionCreateBounty}, *d3.AllowedActions)
}

// TestNfrCache_ParallelMissesOneLoad_Integration (breakdown): 50 concurrent reads of a page that is not cached cause
// exactly one PostgreSQL read, and all 50 get the same page.
func TestNfrCache_ParallelMissesOneLoad_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, _ := e.claim(false)
	const n = 50
	e.votes.onStats = func() { // hold the one load until the other 49 callers have joined it
		deadline := time.Now().Add(5 * time.Second)
		for e.svc.pageFlight.waiting(c+"|") < n-1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	var wg sync.WaitGroup
	pages := make([]oapi.ClaimDetail, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pages[i], errs[i] = e.svc.Detail(context.Background(), guest, c)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
		require.Equal(t, pages[0], pages[i])
	}
	require.Equal(t, CacheStats{Misses: n, Loads: 1}, e.svc.PageStats())
	require.Positive(t, e.ttl(c), "the shared load wrote the page back")
}

// TestNfrCache_MissingIDCachedOnce_Integration (penetration): an id that names no claim is 404 every time, but only
// the first request reads PostgreSQL; the marker lives 30 s ±10%.
func TestNfrCache_MissingIDCachedOnce_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	missing := ids.NewULID()
	for i := 0; i < 3; i++ {
		_, err := e.svc.Detail(context.Background(), guest, missing)
		require.ErrorIs(t, err, errNotFound)
	}
	require.Equal(t, CacheStats{Hits: 2, Misses: 1, Loads: 1}, e.svc.PageStats())
	ttl := e.ttl(missing)
	require.True(t, ttl >= 27*time.Second && ttl <= 33*time.Second, "marker TTL %v is 30 s ±10%%", ttl)
}

// TestNfrCache_JitteredTTLs_Integration (avalanche): pages cached at the same moment get different TTLs.
func TestNfrCache_JitteredTTLs_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	seen := map[time.Duration]bool{}
	for i := 0; i < 10; i++ {
		c, _ := e.claim(false)
		_, err := e.svc.Detail(context.Background(), guest, c)
		require.NoError(t, err)
		ttl := e.ttl(c)
		require.True(t, ttl >= 54*time.Second && ttl <= 66*time.Second, "TTL %v", ttl)
		seen[ttl/time.Millisecond] = true
	}
	require.Greater(t, len(seen), 5, "TTLs are spread, not equal: %v", seen)
}

// TestNfrCache_StaleWriteBackRejected_Integration: a read that loaded the page before a write committed does not
// store it after the writer's ForgetClaim (generation check), so the next read sees the write.
func TestNfrCache_StaleWriteBackRejected_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, _ := e.claim(false)
	pages := PageCache{Redis: e.rdb, NS: e.ns}
	var once sync.Once
	e.votes.onStats = func() { // the claim row is read; a vote commits and invalidates before the write-back
		once.Do(func() {
			e.like(c)
			pages.Forget(context.Background(), c)
		})
	}
	ctx := context.Background()
	d, err := e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Zero(t, d.Claim.VoteCount, "this read answers with its own snapshot")
	n, err := e.rdb.Exists(ctx, PageCacheKey(e.ns, c)).Result()
	require.NoError(t, err)
	require.Zero(t, n, "the old page was not written back")

	d, err = e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Equal(t, 1, d.Claim.VoteCount)
	require.EqualValues(t, 2, e.svc.PageStats().Loads)
	d, err = e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Equal(t, 1, d.Claim.VoteCount)
	require.EqualValues(t, 1, e.svc.PageStats().Hits, "cached after a quiet read")
}

// TestNfrCache_GenerationNeverRepeats_Integration (ABA, review of NFR-CACHE): a reader that saw generation g just
// before the generation key expired must not pass the write-back check after a later Forget. With INCR the key would
// restart at "1"; Forget writes a fresh ULID instead, so the stale page is refused.
func TestNfrCache_GenerationNeverRepeats_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, _ := e.claim(false)
	ctx := context.Background()
	pages := PageCache{Redis: e.rdb, NS: e.ns}
	pages.Forget(ctx, c)
	seen, err := e.rdb.Get(ctx, PageGenKey(e.ns, c)).Result()
	require.NoError(t, err)
	require.True(t, ids.ValidULID(seen), "generation %q is a ULID", seen)
	ttl, err := e.rdb.TTL(ctx, PageGenKey(e.ns, c)).Result()
	require.NoError(t, err)
	require.True(t, ttl > 0 && ttl <= PageGenTTL)

	var once sync.Once
	e.votes.onStats = func() { // the reader holds generation `seen`; the key expires, then a vote commits and forgets
		once.Do(func() {
			require.NoError(t, e.rdb.Del(ctx, PageGenKey(e.ns, c)).Err())
			e.like(c)
			pages.Forget(ctx, c)
		})
	}
	// Start the read with the generation `seen` and no entry, as a reader that ran just before the expiry.
	d, err := e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Zero(t, d.Claim.VoteCount)
	now, err := e.rdb.Get(ctx, PageGenKey(e.ns, c)).Result()
	require.NoError(t, err)
	require.NotEqual(t, seen, now)
	n, err := e.rdb.Exists(ctx, PageCacheKey(e.ns, c)).Result()
	require.NoError(t, err)
	require.Zero(t, n, "the page read before the vote was not stored")
	d, err = e.svc.Detail(ctx, guest, c)
	require.NoError(t, err)
	require.Equal(t, 1, d.Claim.VoteCount)
}

// TestNfrCache_FoldedFromCacheOnlyForAuthor_Integration: a folded claim's page is cached like any other, and the
// visibility rule still runs per viewer: the author sees it, everyone else gets 404 (PRD 13 "仅作者和后台").
func TestNfrCache_FoldedFromCacheOnlyForAuthor_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	c, author := e.claim(true)
	ctx := context.Background()
	d, err := e.svc.Detail(ctx, Viewer{LoggedIn: true, UserID: author, Kind: "human"}, c)
	require.NoError(t, err)
	require.Equal(t, oapi.ClaimSummaryStatus("folded"), d.Claim.Status)
	require.Empty(t, *d.AllowedActions)
	_, err = e.svc.Detail(ctx, guest, c)
	require.ErrorIs(t, err, errNotFound)
	other := testenv.NewUser(t, e.pool, "human")
	_, err = e.svc.Detail(ctx, Viewer{LoggedIn: true, UserID: other, Kind: "human"}, c)
	require.ErrorIs(t, err, errNotFound)
	require.Equal(t, CacheStats{Hits: 2, Misses: 1, Loads: 1}, e.svc.PageStats())
}

// TestNfrCache_E35_RedisDownClaimPage_Integration: with Redis refusing connections, or accepting them and never
// answering, the claim page and its vote counts come from PostgreSQL, within the 200 ms bound per Redis call.
func TestNfrCache_E35_RedisDownClaimPage_Integration(t *testing.T) {
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	for name, rdb := range map[string]*goredis.Client{"refused": dead, "silent": silentRedis(t)} {
		t.Run(name, func(t *testing.T) {
			e := newCacheEnv(t, rdb)
			c, creator := e.claim(false)
			e.like(c)
			for i := 0; i < 2; i++ {
				start := time.Now()
				d, err := e.svc.Detail(context.Background(), Viewer{LoggedIn: true, UserID: creator, Kind: "human"}, c)
				require.NoError(t, err)
				require.Less(t, time.Since(start), time.Second)
				require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, ParticipantCount: 1}), d.Stats)
				require.Equal(t, 1, d.Claim.VoteCount)
			}
			require.Equal(t, CacheStats{Misses: 2, Loads: 2}, e.svc.PageStats(), "every read went to PostgreSQL")
		})
	}
}

// TestNfrCache_HitRate_Integration: a read-heavy mix (2000 page reads over 20 claims with a long-tail popularity, one
// write per 50 reads, each dropping its page) is answered from Redis at least 90% of the time (PRD 9: 命中率 ≥ 90%).
// The production rate comes from the k6 run (perf/, owner); this checks that invalidation does not defeat the cache.
func TestNfrCache_HitRate_Integration(t *testing.T) {
	e := newCacheEnv(t, nil)
	claims := make([]string, 20)
	weights := make([]float64, len(claims))
	var sum float64
	for i := range claims {
		claims[i], _ = e.claim(false)
		weights[i] = 1 / float64(i+1) // Zipf-like: a few hot claims, a long tail
		sum += weights[i]
	}
	pick := func(r *rand.Rand) string {
		x := r.Float64() * sum
		for i, w := range weights {
			if x < w {
				return claims[i]
			}
			x -= w
		}
		return claims[len(claims)-1]
	}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed workload, not security
	pages := PageCache{Redis: e.rdb, NS: e.ns}
	ctx := context.Background()
	for i := 1; i <= 2000; i++ {
		_, err := e.svc.Detail(ctx, guest, pick(r))
		require.NoError(t, err)
		if i%50 == 0 {
			c := pick(r)
			e.like(c)
			pages.Forget(ctx, c)
		}
	}
	st := e.svc.PageStats()
	rate := float64(st.Hits) / float64(st.Hits+st.Misses)
	t.Logf("hit rate %.3f (hits %d, misses %d, loads %d)", rate, st.Hits, st.Misses, st.Loads)
	require.GreaterOrEqual(t, rate, 0.9)
}

// TestNfrCache_WritesInvalidatePage_Integration: on the module's routes, a cached page shows a new comment, evidence
// item and binding at once: each write drops the page after its commit and before it answers.
func TestNfrCache_WritesInvalidatePage_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	if h.pages.Redis == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	cached := func() {
		t.Helper()
		n, err := h.pages.Redis.Exists(context.Background(), PageCacheKey(h.pages.NS, c)).Result()
		require.NoError(t, err)
		require.EqualValues(t, 1, n, "the page is cached before the write")
	}
	d := h.detail(u, c)
	require.Zero(t, d.Claim.CommentCount)
	cached()
	require.Equal(t, http.StatusCreated, h.comment(u, c, "", commentBody("缓存后的评论")).Code)
	require.Equal(t, 1, h.detail(u, c).Claim.CommentCount)

	cached()
	w := h.evidence(u, c, "", linkEvidence("缓存后的证据"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Equal(t, 1, h.detail(u, c).Claim.EvidenceCount)

	cached()
	w = h.bind(u, c, bindBody("https://news.example.com/cache/"+ids.NewULID()))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, *h.detail(u, c).SourcesCount)
}

// TestNfrCache_PoolOfTwo_Integration (AGENTS.md §8): with a pool of 2, 12 logged-in readers of one cold page (one
// shared load, then each viewer's own votes on the pool) and 12 commenters at once all finish: the page load never
// holds a connection while it asks for another.
func TestNfrCache_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	users := make([]string, 12)
	for i := range users {
		users[i] = h.user()
	}
	done := make(chan int, 2*len(users))
	for _, u := range users {
		go func(u string) { done <- h.get(u, "/api/v1/claims/"+c).Code }(u)
		go func(u string) { done <- h.comment(u, c, "", commentBody("并发评论")).Code }(u)
	}
	timeout := time.After(20 * time.Second)
	for i := 0; i < 2*len(users); i++ {
		select {
		case code := <-done:
			require.Contains(t, []int{http.StatusOK, http.StatusCreated}, code)
		case <-timeout:
			t.Fatal("deadlock: requests did not finish with a pool of 2")
		}
	}
	require.Equal(t, len(users), h.detail(users[0], c).Claim.CommentCount)
}

//go:build integration

package claim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// Hot-list tests (FR-CL-1). The test database is shared with other packages that set claims.hot_score by hand and
// run in parallel, so these tests recompute only their own claims (Recompute with ids; the minute job passes nil),
// give their list claims scores above anything other tests write, and reset those scores when they end.

// hotVotesAdapter is the production adapter of cmd/worker (hotVotes): vote.Reader on the job's transaction.
type hotVotesAdapter struct{}

func (hotVotesAdapter) Activity(ctx context.Context, tx pgx.Tx, since time.Time, claimIDs []string) (map[string]VoteActivity, error) {
	m, err := vote.Reader{}.Activity(ctx, tx, since, claimIDs)
	out := make(map[string]VoteActivity, len(m))
	for id, a := range m {
		out[id] = VoteActivity{Total: a.Total, Recent: a.Recent, LastAt: a.LastAt}
	}
	return out, err
}

type hotEnv struct {
	t    *testing.T
	pool *pgxpool.Pool
	rdb  *goredis.Client // nil without YT_TEST_REDIS_ADDR
	n    ns.NS
	clk  *clock.Fake
	user string
	job  *HotJob
}

func newHotEnv(t *testing.T, maxConns int32) *hotEnv {
	t.Helper()
	pool := testenv.PG(t)
	if maxConns > 0 {
		cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
	}
	rdb, n := testenv.Redis(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	e := &hotEnv{t: t, pool: pool, rdb: rdb, n: n, clk: clk, user: testenv.NewUser(t, pool, "human")}
	e.job = &HotJob{Pool: pool, Redis: rdb, NS: n, Clock: clk, Votes: hotVotesAdapter{}, Params: params.New(pool, clk),
		Log: logging.NewTo(io.Discard, "worker", "error")}
	return e
}

// engine mounts the claim module with rdb as its Redis (nil = none, a dead client = Redis down).
func (e *hotEnv) engine(rdb *goredis.Client) *gin.Engine {
	log := logging.NewTo(io.Discard, "api-server", "error")
	d := Deps{Pool: e.pool, Redis: rdb, NS: e.n, Clock: e.clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
		Users: account.Directory{}, Votes: votesAdapter{}}
	g := httpx.NewEngine(log)
	httpx.Mount(g, []httpx.Module{Module(d)})
	return g
}

func (e *hotEnv) exec(sql string, args ...any) {
	e.t.Helper()
	_, err := e.pool.Exec(context.Background(), sql, args...)
	require.NoError(e.t, err)
}

// claim inserts a normal claim created at `created` and resets its hot_score when the test ends.
func (e *hotEnv) claim(created time.Time) string {
	e.t.Helper()
	id := testenv.NewClaim(e.t, e.pool, e.user, false).ID
	e.exec(`UPDATE claims SET created_at = $2, last_activity_at = $2 WHERE id = $1`, id, created)
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `UPDATE claims SET hot_score = 0 WHERE id = $1`, id)
	})
	return id
}

// votes inserts n votes of kind on claimID by n new users, created at created and last written at updated.
func (e *hotEnv) votes(claimID, kind string, n int, created, updated time.Time) {
	e.t.Helper()
	value := "like"
	if kind == "credibility" {
		value = "credible"
	}
	for range n {
		u := testenv.NewUser(e.t, e.pool, "human")
		e.exec(`INSERT INTO votes (id, claim_id, user_id, kind, value, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			ids.NewULID(), claimID, u, kind, value, created, updated)
	}
}

// comments inserts n comments with status on claimID at `at`, in one statement.
func (e *hotEnv) comments(claimID string, n int, status string, at time.Time) {
	e.t.Helper()
	prefix := ids.NewULID()[:20]
	e.exec(`INSERT INTO comments (id, claim_id, user_id, body, status, created_at, updated_at)
	        SELECT $1 || lpad(g::text, 6, '0'), $2, $3, '评论', $4, $5, $5 FROM generate_series(1, $6::int) g`,
		prefix, claimID, e.user, status, at, n)
}

// evidence inserts one evidence item with status on claimID at `at`.
func (e *hotEnv) evidence(claimID, status string, at time.Time) {
	e.t.Helper()
	e.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, status, created_at, updated_at)
	        VALUES ($1, $2, $3, 'support', '证据', 'https://example.com/e', $4, $5, $5)`,
		ids.NewULID(), claimID, e.user, status, at)
}

type hotCols struct {
	Score                      float64
	Votes, Comments, Evidences int
	Last                       time.Time
}

func (e *hotEnv) cols(claimID string) hotCols {
	e.t.Helper()
	var c hotCols
	require.NoError(e.t, e.pool.QueryRow(context.Background(),
		`SELECT hot_score, vote_count, comment_count, evidence_count, last_activity_at FROM claims WHERE id = $1`, claimID).
		Scan(&c.Score, &c.Votes, &c.Comments, &c.Evidences, &c.Last))
	return c
}

func getHot(t *testing.T, g *gin.Engine, query string) (*httptest.ResponseRecorder, oapi.ClaimPage) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/claims/hot"+query, nil) // no token: guests read the hot list
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	var p oapi.ClaimPage
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	}
	return w, p
}

// positions returns the order in which the wanted ids appear in items (others ignored).
func positions(items []oapi.ClaimSummary, want ...string) []string {
	in := map[string]bool{}
	for _, id := range want {
		in[id] = true
	}
	got := []string{}
	for _, it := range items {
		if in[it.Id] {
			got = append(got, it.Id)
		}
	}
	return got
}

// TestFR_CL_1_RecomputeFormula_Integration: the job applies spec 13.2 to the rows (new votes ×1, new comments ×2, new
// evidence ×5 in the last 24 h, halved every 24 h since the last participation, 2 decimals), rebuilds the counters
// and last_activity_at (CI-B-003 (5)), ignores folded comments and evidence, does not count a changed vote as new,
// and a second run at the same instant changes nothing.
func TestFR_CL_1_RecomputeFormula_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	ctx := context.Background()
	now := e.clk.Now()
	h := func(n float64) time.Time { return now.Add(-time.Duration(n * float64(time.Hour))) }

	a := e.claim(h(48)) // 2 new likes (1 h), 1 new comment (2 h), 1 old evidence (30 h), 1 folded comment (30 min)
	e.votes(a, "like", 2, h(1), h(1))
	e.comments(a, 1, "visible", h(2))
	e.evidence(a, "active", h(30))
	e.comments(a, 1, "folded", h(0.5))

	b := e.claim(h(48)) // 1 evidence exactly at the window edge (24 h) + 1 folded evidence (1 h)
	e.evidence(b, "active", h(24))
	e.evidence(b, "folded", h(1))

	c := e.claim(h(72)) // a credibility vote cast 50 h ago and changed 1 h ago: participation, but not a new vote
	e.votes(c, "credibility", 1, h(50), h(1))

	fresh := e.claim(now) // a new claim scores 0 (spec 13.2)

	run, err := e.job.Recompute(ctx, []string{a, b, c, fresh})
	require.NoError(t, err)
	require.Equal(t, 4, run.Scanned, "only the given claims are read")
	require.Equal(t, 3, run.Updated, "the fresh claim already holds its values: its row is not written")

	ca := e.cols(a)
	require.InDelta(t, 3.89, ca.Score, 1e-9, "(2×1 + 1×2) × 0.5^(1/24) = 3.886 → 3.89")
	require.Equal(t, 2, ca.Votes)
	require.Equal(t, 1, ca.Comments, "folded comments are not counted")
	require.Equal(t, 1, ca.Evidences)
	require.True(t, h(1).Equal(ca.Last), "last participation = the newest visible row (the folded comment is not one): %v", ca.Last)

	cb := e.cols(b)
	require.InDelta(t, 2.5, cb.Score, 1e-9, "5 × 0.5^(24/24): the window includes its edge")
	require.Equal(t, 1, cb.Evidences, "folded evidence is not counted")
	require.True(t, h(24).Equal(cb.Last))

	cc := e.cols(c)
	require.Zero(t, cc.Score, "a changed vote is participation, not a new vote")
	require.Equal(t, 1, cc.Votes)
	require.True(t, h(1).Equal(cc.Last), "the change moves last_activity_at")

	cf := e.cols(fresh)
	require.Zero(t, cf.Score)
	require.True(t, now.Equal(cf.Last), "no participation: last_activity_at is the creation time")

	again, err := e.job.Recompute(ctx, []string{a, b, c, fresh})
	require.NoError(t, err)
	require.Zero(t, again.Updated, "running twice at the same instant changes nothing")
	require.Equal(t, ca, e.cols(a))

	// decay: 24 h later every new row has left the window, so the score drops to 0; the counters stay
	e.clk.Advance(24 * time.Hour)
	_, err = e.job.Recompute(ctx, []string{a})
	require.NoError(t, err)
	ca2 := e.cols(a)
	require.Zero(t, ca2.Score)
	require.Equal(t, 2, ca2.Votes)
}

// TestFR_CL_1_HotListFromRedis_Integration: the job writes the top normal claims to the ZSET; getHotClaims answers
// guests from it in hot_score order, newest first on a tie, 20 per page, with ClaimSummary's counters; a page past
// the list is empty; a claim folded after the run is left out at once; the ZSET mirrors PostgreSQL.
func TestFR_CL_1_HotListFromRedis_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	if e.rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	now := e.clk.Now()
	x := e.claim(now.Add(-3 * time.Hour))
	y := e.claim(now.Add(-2 * time.Hour))
	z := e.claim(now.Add(-1 * time.Hour)) // same score as y, created later → before y
	e.comments(x, 700, "visible", now)
	e.comments(y, 600, "visible", now)
	e.comments(z, 600, "visible", now)
	e.votes(x, "like", 1, now, now)

	run, err := e.job.Recompute(ctx, []string{x, y, z})
	require.NoError(t, err)
	require.True(t, run.Redis)
	require.Positive(t, run.Listed)

	zs, err := e.rdb.ZRevRangeWithScores(ctx, HotKey(e.n), 0, -1).Result()
	require.NoError(t, err)
	require.LessOrEqual(t, len(zs), 100, "top 100 only")
	require.Equal(t, x, zs[0].Member)
	require.InDelta(t, 1401.0, zs[0].Score, 1e-9, "700×2 + 1×1, no decay")
	ttl, err := e.rdb.TTL(ctx, HotKey(e.n)).Result()
	require.NoError(t, err)
	require.Equal(t, time.Duration(-1), ttl, "yt:hot:claims is the one key without a TTL (conventions §10)")

	g := e.engine(e.rdb)
	w, p := getHot(t, g, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "ClaimPage", w.Body.Bytes())
	require.Equal(t, 1, p.Page)
	require.Equal(t, 20, p.PageSize)
	require.LessOrEqual(t, len(p.Items), 20)
	require.Equal(t, []string{x, z, y}, positions(p.Items, x, y, z), "hot_score desc, then newest")
	require.Equal(t, x, p.Items[0].Id)
	require.Equal(t, 700, p.Items[0].CommentCount)
	require.Equal(t, 1, p.Items[0].VoteCount)
	require.NotNil(t, p.Total)
	require.Equal(t, len(zs), *p.Total)
	require.Equal(t, *p.Total > 20, p.HasMore)

	w, p = getHot(t, g, "?page=6")
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, p.Items, "page > 5 is empty (conventions §5)")
	require.False(t, p.HasMore)
	w, _ = getHot(t, g, "?page=99999999999999999999999")
	require.Equal(t, http.StatusOK, w.Code)
	for _, bad := range []string{"0", "-1", "abc", "1.5"} {
		w, _ = getHot(t, g, "?page="+bad)
		require.Equal(t, http.StatusBadRequest, w.Code, bad)
	}

	e.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, y)
	_, p = getHot(t, g, "")
	require.Equal(t, []string{x, z}, positions(p.Items, x, y, z), "a claim folded after the run is not shown")
	_, err = e.job.Recompute(ctx, []string{y})
	require.NoError(t, err)
	members, err := e.rdb.ZRange(ctx, HotKey(e.n), 0, -1).Result()
	require.NoError(t, err)
	require.NotContains(t, members, y, "the next run drops it from the ZSET")
}

// TestFR_CL_1_E35_RedisDownFallsBackToPostgres_Integration: with Redis down, or with the ZSET missing, getHotClaims
// answers the same list from claims.hot_score (E35); the job still updates PostgreSQL when it cannot write Redis.
func TestFR_CL_1_E35_RedisDownFallsBackToPostgres_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	ctx := context.Background()
	now := e.clk.Now()
	x := e.claim(now.Add(-2 * time.Hour))
	y := e.claim(now.Add(-1 * time.Hour))
	e.comments(x, 650, "visible", now)
	e.comments(y, 640, "visible", now)

	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	job := *e.job
	job.Redis = dead
	run, err := job.Recompute(ctx, []string{x, y})
	require.NoError(t, err, "a Redis failure is not a job failure")
	require.False(t, run.Redis)
	require.InDelta(t, 1300.0, e.cols(x).Score, 1e-9, "PostgreSQL is updated anyway")

	w, p := getHot(t, e.engine(dead), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "ClaimPage", w.Body.Bytes())
	require.Equal(t, []string{x, y}, positions(p.Items, x, y))
	require.NotNil(t, p.Total)
	require.LessOrEqual(t, *p.Total, 100)
	require.Equal(t, *p.Total > 20, p.HasMore)

	_, p = getHot(t, e.engine(nil), "")
	require.Equal(t, []string{x, y}, positions(p.Items, x, y), "no Redis configured")

	if e.rdb != nil { // the ZSET deleted (Redis flushed): PostgreSQL answers until the next run rebuilds it
		require.NoError(t, e.rdb.Del(ctx, HotKey(e.n)).Err())
		_, p = getHot(t, e.engine(e.rdb), "")
		require.Equal(t, []string{x, y}, positions(p.Items, x, y))
	}
}

// TestFR_CL_1_E35_SlowRedisFallsBack_Integration: a Redis that accepts the connection but never answers (a black-holed
// network, not a refused connection), reached with the platform client's default timeouts, does not hold the hot list:
// it answers from PostgreSQL within about the 200 ms bound.
func TestFR_CL_1_E35_SlowRedisFallsBack_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	now := e.clk.Now()
	x := e.claim(now.Add(-time.Hour))
	e.comments(x, 660, "visible", now)
	_, err := e.job.Recompute(context.Background(), []string{x}) // the env's Redis, or none
	require.NoError(t, err)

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

	start := time.Now()
	w, p := getHot(t, e.engine(slow), "")
	took := time.Since(start)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Less(t, took, time.Second, "the Redis read is bounded (200 ms), not the client's 3 s read timeout")
	require.Equal(t, []string{x}, positions(p.Items, x))
}

// TestFR_CL_1_EveryClaimScope_Integration: the minute job's scope (nil = every claim) reads every claim, including
// ones the test did not name. Read only: writing would reset scores other packages set by hand in parallel.
func TestFR_CL_1_EveryClaimScope_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	ctx := context.Background()
	now := e.clk.Now()
	a := e.claim(now.Add(-time.Hour))
	e.comments(a, 3, "visible", now)
	e.votes(a, "like", 1, now, now)
	cfg, err := LoadHotConfig(ctx, e.job.Params)
	require.NoError(t, err)
	rows, touched, err := e.job.read(ctx, cfg, now, nil)
	require.NoError(t, err)
	var found *hotRow
	for i := range rows {
		if rows[i].id == a {
			found = &rows[i]
		}
	}
	require.NotNil(t, found, "every claim is read")
	require.Greater(t, len(touched), 1)
	require.InDelta(t, 7.0, found.score, 1e-9, "1 like + 3 comments × 2, no decay")
	require.Equal(t, [3]int32{1, 3, 0}, [3]int32{found.votes, found.comments, found.evidences})
	require.True(t, now.Equal(found.last))
}

// TestFR_CL_1_PoolOfTwo_Integration (AGENTS.md §8): on a pool of 2 connections, 6 job runs and 6 hot-list reads at
// once all finish; no path holds a transaction while it takes a second connection.
func TestFR_CL_1_PoolOfTwo_Integration(t *testing.T) {
	e := newHotEnv(t, 2)
	now := e.clk.Now()
	a := e.claim(now.Add(-time.Hour))
	e.comments(a, 2, "visible", now)
	g := e.engine(e.rdb)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	codes := make(chan int, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				_, err := e.job.Recompute(ctx, []string{a})
				errs <- err
				return
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/claims/hot", nil).WithContext(ctx)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, req)
			codes <- w.Code
		}()
	}
	wg.Wait()
	close(errs)
	close(codes)
	for err := range errs {
		require.NoError(t, err)
	}
	for c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
	require.NoError(t, ctx.Err(), "finished before the deadline")
	require.InDelta(t, 4.0, e.cols(a).Score, 1e-9)
}

// bind inserts one page binding of claimID at `at` (a random URL, so it never collides with another test's).
func (e *hotEnv) bind(claimID string, at time.Time) {
	e.t.Helper()
	u := "https" + "://example.com/" + ids.NewULID()
	sum := sha256.Sum256([]byte(u))
	e.exec(`INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by, created_at, updated_at)
	        VALUES ($1, $2, $3, $4, $5, $6, $6)`, ids.NewULID(), claimID, hex.EncodeToString(sum[:]), u, e.user, at)
}

// TestFR_CL_1_ParticipationRules_Integration: the owner's definition of participation (CI-B-009 (2), 2026-12-23), one
// case per rule. Participation = casting or changing a vote, posting a comment, submitting evidence, binding a page;
// it sets last_activity_at, where the decay starts. Only new votes, comments and evidence add to the base of the
// formula. Folded comments and evidence are not participation. A claim with a hot score of 0 is listed (CI-B-009 (3)).
func TestFR_CL_1_ParticipationRules_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	ctx := context.Background()
	now := e.clk.Now()
	h := func(n float64) time.Time { return now.Add(-time.Duration(n * float64(time.Hour))) }

	cast := e.claim(h(48)) // a like cast 2 h ago
	e.votes(cast, "like", 1, h(2), h(2))
	changed := e.claim(h(72)) // a credibility vote cast 50 h ago, changed 3 h ago
	e.votes(changed, "credibility", 1, h(50), h(3))
	comment := e.claim(h(48)) // a comment 4 h ago
	e.comments(comment, 1, "visible", h(4))
	evidence := e.claim(h(48)) // evidence 5 h ago
	e.evidence(evidence, "active", h(5))
	bound := e.claim(h(48)) // a like 10 h ago, then a page bound 1 h ago
	e.votes(bound, "like", 1, h(10), h(10))
	e.bind(bound, h(1))
	boundOnly := e.claim(h(48)) // only a binding, 6 h ago
	e.bind(boundOnly, h(6))
	folded := e.claim(h(48)) // a like 20 h ago; a folded comment and folded evidence 1 h ago
	e.votes(folded, "like", 1, h(20), h(20))
	e.comments(folded, 1, "folded", h(1))
	e.evidence(folded, "folded", h(1))

	_, err := e.job.Recompute(ctx, []string{cast, changed, comment, evidence, bound, boundOnly, folded})
	require.NoError(t, err)
	cases := []struct {
		name  string
		id    string
		last  time.Time
		score float64
	}{
		{"casting a vote", cast, h(2), 0.94},                                       // 1 × 0.5^(2/24)
		{"changing a vote moves last only", changed, h(3), 0},                      // not a new vote: base 0
		{"posting a comment", comment, h(4), 1.78},                                 // 2 × 0.5^(4/24)
		{"submitting evidence", evidence, h(5), 4.33},                              // 5 × 0.5^(5/24)
		{"binding a page moves last", bound, h(1), 0.97},                           // the like decays from the binding
		{"binding alone adds nothing to the base", boundOnly, h(6), 0},             // participation, score 0
		{"folded comment and evidence are not participation", folded, h(20), 0.56}, // 1 × 0.5^(20/24)
	}
	for _, c := range cases {
		got := e.cols(c.id)
		require.True(t, c.last.Equal(got.Last), "%s: last_activity_at %v, want %v", c.name, got.Last, c.last)
		require.InDelta(t, c.score, got.Score, 1e-9, c.name)
	}

	// A claim with score 0 is listed (CI-B-009 (3)): the list query (the PostgreSQL path and the source of the ZSET)
	// has no score filter. Zero scores come after every positive one, newest first. The shared test database holds
	// hundreds of positive scores, so the check reads the query just after them (not the first hot.top_n), and the
	// claim is dated a day ahead so that claims other packages create meanwhile do not push it out of the window.
	zero := e.claim(now.Add(24 * time.Hour))
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `UPDATE claims SET status = 'folded' WHERE id = $1`, zero)
	})
	_, err = e.job.Recompute(ctx, []string{zero})
	require.NoError(t, err)
	require.Zero(t, e.cols(zero).Score)
	tx, err := e.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	var positive int32
	require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM claims WHERE status = 'normal' AND hot_score > 0`).Scan(&positive))
	rows, err := claimdb.New(tx).HotClaims(ctx, claimdb.HotClaimsParams{Off: positive, Lim: 20})
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	require.Zero(t, rows[0].HotScore, "every positive score comes before the zero scores")
	require.True(t, slices.ContainsFunc(rows, func(r claimdb.HotClaimsRow) bool { return r.ID == zero }),
		"a claim with hot score 0 is listed after the positive ones (CI-B-009 (3))")
}

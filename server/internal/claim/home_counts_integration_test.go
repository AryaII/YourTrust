//go:build integration

package claim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// The home page's filter and three counts (CI-C-010): verdict_filter on getHotClaims and searchClaims, and
// ClaimSummary.sources_count, recent_participants and recent_evidence on every operation that returns a ClaimSummary.

// listScore is far above any hot_score other tests write, so this file's claims are the top of the hot list.
const listScore = 1e9

// stateClaim inserts a normal claim with this verdict state (and a verdict where the state needs one), title and
// hot_score; it puts the row back to no verdict and score 0 when the test ends.
func (e *hotEnv) stateClaim(state, title string, score float64) string {
	e.t.Helper()
	id := testenv.NewClaim(e.t, e.pool, e.user, false).ID
	var verdict *string
	if state == "provisional" || state == "final" {
		v := "supported"
		verdict = &v
	}
	e.exec(`UPDATE claims SET verdict_state = $2, verdict = $3, title = $4, hot_score = $5 WHERE id = $1`,
		id, state, verdict, title, score)
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(),
			`UPDATE claims SET verdict_state = 'no_verdict', verdict = NULL, hot_score = 0 WHERE id = $1`, id)
	})
	return id
}

func states(items []oapi.ClaimSummary) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		out[string(it.VerdictState)] = true
	}
	return out
}

func ids2(items []oapi.ClaimSummary) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Id)
	}
	return out
}

// TestFR_CL_1_VerdictFilter_Integration (CI-C-010 (1)): verdict_filter filters the hot list (at most hot.top_n
// claims) before paging, on the Redis path and on the PostgreSQL fallback (E35), so total and the pages are those of
// the filtered list: open = no_verdict and in_review, provisional, final; absent = every state; a folded claim is in
// neither the items nor total; an unknown value is 400.
func TestFR_CL_1_VerdictFilter_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	ctx := context.Background()
	m := marker()
	// 21 provisional claims (one more than a page), two open ones, one final; scores fix their order
	var prov []string
	for i := range 21 {
		prov = append(prov, e.stateClaim("provisional", "暂定说法 "+m, listScore+float64(100-i)))
	}
	noVerdict := e.stateClaim("no_verdict", "尚无定论 "+m, listScore+200)
	inReview := e.stateClaim("in_review", "评审中 "+m, listScore+150)
	final := e.stateClaim("final", "定论说法 "+m, listScore+50)
	folded := e.stateClaim("provisional", "已折叠 "+m, listScore+300)
	e.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, folded)
	mine := append(append([]string{folded, noVerdict, inReview}, prov...), final)

	check := func(name string, g *gin.Engine, wantTotal func(states []string) int) {
		t.Helper()
		for _, tc := range []struct {
			filter string
			states []string
			want   []string // this test's claims on page 1, in order
		}{
			{"open", []string{"no_verdict", "in_review"}, []string{noVerdict, inReview}},
			{"provisional", []string{"provisional"}, prov[:20]},
			{"final", []string{"final"}, []string{final}},
		} {
			w, p := getHot(t, g, "?verdict_filter="+tc.filter)
			require.Equal(t, http.StatusOK, w.Code, "%s %s: %s", name, tc.filter, w.Body.String())
			schemaCheck(t, "ClaimPage", w.Body.Bytes())
			for st := range states(p.Items) {
				require.Contains(t, tc.states, st, "%s %s: only claims of the filter", name, tc.filter)
			}
			require.Equal(t, tc.want, positions(p.Items, mine...), "%s %s", name, tc.filter)
			require.NotNil(t, p.Total)
			require.Equal(t, wantTotal(tc.states), *p.Total, "%s %s: total counts the filtered list", name, tc.filter)
			require.Equal(t, *p.Total > 20, p.HasMore, "%s %s", name, tc.filter)
		}
		_, p := getHot(t, g, "?verdict_filter=provisional&page=2")
		require.Equal(t, prov[20:], positions(p.Items, mine...), "%s: page 2 of the filtered list", name)
		_, p = getHot(t, g, "")
		require.Equal(t, []string{noVerdict, inReview}, positions(p.Items, noVerdict, inReview, folded), "%s: no filter", name)
		for _, bad := range []string{"", "no_verdict", "in_review", "OPEN", "all"} {
			w, _ := getHot(t, g, "?verdict_filter="+url.QueryEscape(bad))
			require.Equal(t, http.StatusBadRequest, w.Code, "%s %q", name, bad)
		}
	}

	// PostgreSQL (no Redis): the filter applies to the top hot.top_n normal claims
	cfg, err := LoadHotListConfig(ctx, e.job.Params)
	require.NoError(t, err)
	pgTotal := func(states []string) int {
		var n int
		require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT verdict_state FROM claims WHERE status = 'normal'
			ORDER BY hot_score DESC, created_at DESC, id DESC LIMIT $1) t WHERE verdict_state = ANY($2)`, cfg.TopN, states).Scan(&n))
		return n
	}
	check("postgres", e.engine(nil), pgTotal)

	if e.rdb == nil {
		t.Log("no YT_TEST_REDIS_ADDR: Redis path not run")
		return
	}
	// Redis: the ZSET holds this test's claims only (the folded one too, as between a fold and the next run)
	key := HotKey(e.n)
	require.NoError(t, e.rdb.Del(ctx, key).Err())
	t.Cleanup(func() { _ = e.rdb.Del(context.Background(), key).Err() })
	for _, id := range mine {
		var s float64
		require.NoError(t, e.pool.QueryRow(ctx, `SELECT hot_score FROM claims WHERE id = $1`, id).Scan(&s))
		require.NoError(t, e.rdb.ZAdd(ctx, key, goredis.Z{Score: s, Member: id}).Err())
	}
	redisTotal := map[string]int{"no_verdict,in_review": 2, "provisional": 21, "final": 1}
	check("redis", e.engine(e.rdb), func(states []string) int { return redisTotal[strings.Join(states, ",")] })
}

// TestFR_CL_2_VerdictFilter_Integration (CI-C-010 (1)): searchClaims with verdict_filter on the PostgreSQL path, for
// a keyword and for the newest claims (no keyword): only claims of those states, total counts them; an unknown
// value is 400.
func TestFR_CL_2_VerdictFilter_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	h := newHarness(t, 0, nil)
	m := marker()
	open1 := e.stateClaim("no_verdict", "筛选测试说法 "+m, 0)
	open2 := e.stateClaim("in_review", "筛选测试说法二 "+m, 0)
	prov := e.stateClaim("provisional", "筛选测试说法三 "+m, 0)
	final := e.stateClaim("final", "筛选测试说法四 "+m, 0)
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"", []string{open1, open2, prov, final}},
		{"open", []string{open1, open2}},
		{"provisional", []string{prov}},
		{"final", []string{final}},
	} {
		v := url.Values{"q": {m}}
		if tc.filter != "" {
			v.Set("verdict_filter", tc.filter)
		}
		w, p := h.search(v)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.ElementsMatch(t, tc.want, ids2(p.Items), tc.filter)
		require.Equal(t, len(tc.want), *p.Total, tc.filter)
	}
	_, p := h.search(url.Values{"verdict_filter": {"final"}, "page_size": {"50"}})
	require.Equal(t, map[string]bool{"final": true}, states(p.Items), "newest claims, filtered")
	require.Contains(t, ids2(p.Items), final)
	w, _ := h.search(url.Values{"q": {m}, "verdict_filter": {"in_review"}})
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// TestNfrEs_VerdictFilter_Integration (CI-C-010 (1)): the Elasticsearch path filters with a term filter on
// verdict_state and answers what the PostgreSQL fallback answers; a claim whose state changed after it was indexed is
// left out of the page (rows come from PostgreSQL).
func TestNfrEs_VerdictFilter_Integration(t *testing.T) {
	x := testESIndex(t)
	e := newHotEnv(t, 0)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	tag := strings.ToLower(ids.NewULID()[18:])
	title := "疫苗导致过敏反应 " + tag
	open1 := e.stateClaim("no_verdict", title, 0)
	open2 := e.stateClaim("in_review", title+" 评审", 0)
	prov := e.stateClaim("provisional", title+" 暂定", 0)
	final := e.stateClaim("final", title+" 定论", 0)
	indexIDs(t, x, e.pool, open1, open2, prov, final)

	es := ESSearcher{ES: x.ES, Alias: x.Alias, Pool: e.pool}
	pg := PGSearcher{Pool: e.pool}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"open", []string{open1, open2}},
		{"provisional", []string{prov}},
		{"final", []string{final}},
	} {
		st, ok := VerdictStates(tc.filter)
		require.True(t, ok)
		q := SearchQuery{Q: "疫苗 过敏 " + tag, Page: 1, PageSize: 20, Threshold: 0.3, States: st}
		r, err := es.Search(ctx, q)
		require.NoError(t, err)
		require.ElementsMatch(t, tc.want, itemIDs(r), "ES %s", tc.filter)
		require.Equal(t, int64(len(tc.want)), r.Total, "ES %s", tc.filter)
		q.Q = tag // the same claims through pg_trgm (the Latin tag matches every title)
		r, err = pg.Search(ctx, q)
		require.NoError(t, err)
		require.ElementsMatch(t, tc.want, itemIDs(r), "PostgreSQL %s", tc.filter)
		require.Equal(t, int64(len(tc.want)), r.Total, "PostgreSQL %s", tc.filter)
	}

	h := newHarness(t, 0, es)
	w, p := h.search(url.Values{"q": {"疫苗 过敏 " + tag}, "verdict_filter": {"provisional"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{prov}, ids2(p.Items), "through the handler")

	e.exec(`UPDATE claims SET verdict_state = 'final', verdict = 'refuted' WHERE id = $1`, prov) // not re-indexed
	st, _ := VerdictStates("provisional")
	r, err := es.Search(ctx, SearchQuery{Q: "疫苗 过敏 " + tag, Page: 1, PageSize: 20, States: st})
	require.NoError(t, err)
	require.Empty(t, r.Items, "a state changed since indexing is not shown under the old filter")
}

// countsEnv adds the rows of the three counts with chosen authors and times.
type countsEnv struct{ *hotEnv }

func (c countsEnv) vote(claimID, user, kind, value string, created, updated time.Time) {
	c.exec(`INSERT INTO votes (id, claim_id, user_id, kind, value, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		ids.NewULID(), claimID, user, kind, value, created, updated)
}

func (c countsEnv) comment(claimID, user, status string, at time.Time) {
	c.exec(`INSERT INTO comments (id, claim_id, user_id, body, status, created_at, updated_at) VALUES ($1, $2, $3, '评论', $4, $5, $5)`,
		ids.NewULID(), claimID, user, status, at)
}

func (c countsEnv) evidence(claimID, user, status string, at time.Time) {
	c.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, status, created_at, updated_at)
	        VALUES ($1, $2, $3, 'support', '证据', 'https://example.com/e', $4, $5, $5)`, ids.NewULID(), claimID, user, status, at)
}

func (c countsEnv) bind(claimID string) {
	id := ids.NewULID()
	u := "https://example.com/" + id
	sum := sha256.Sum256([]byte(u))
	c.exec(`INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by) VALUES ($1, $2, $3, $4, $5)`,
		id, claimID, hex.EncodeToString(sum[:]), u, c.user)
}

type counts struct{ Sources, Participants, Evidence int }

func countsOf(t *testing.T, s oapi.ClaimSummary) counts {
	t.Helper()
	require.NotNil(t, s.SourcesCount, "sources_count is sent")
	require.NotNil(t, s.RecentParticipants, "recent_participants is sent")
	require.NotNil(t, s.RecentEvidence, "recent_evidence is sent")
	return counts{*s.SourcesCount, *s.RecentParticipants, *s.RecentEvidence}
}

func find(t *testing.T, items []oapi.ClaimSummary, id string) oapi.ClaimSummary {
	t.Helper()
	for _, it := range items {
		if it.Id == id {
			return it
		}
	}
	t.Fatalf("claim %s not in the list", id)
	return oapi.ClaimSummary{}
}

// TestFR_CL_1_SummaryCounts_Integration (CI-C-010 (2)(3)): sources_count is the number of bound pages;
// recent_participants the distinct users who voted (cast or changed), commented or submitted evidence in the last 24
// hours; recent_evidence the active evidence of the last 24 hours. Activity one second inside the window counts, one
// second outside does not (fake clock); folded comments and evidence do not count; a user active three ways counts
// once. The same numbers on the hot list, a keyword search, the newest list, getClaim (guest, logged-in user, and the
// author of the claim once it is folded) and both lookup steps.
func TestFR_CL_1_SummaryCounts_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	c := countsEnv{e}
	ctx := context.Background()
	now := e.clk.Now()
	inside, outside := now.Add(-RecentWindow+time.Second), now.Add(-RecentWindow-time.Second)
	m := marker()
	id := e.stateClaim("no_verdict", "今日计数测试说法 "+m, listScore+1000)
	e.exec(`UPDATE claims SET created_at = $2 WHERE id = $1`, id, now.Add(-48*time.Hour))
	u := func() string { return testenv.NewUser(t, e.pool, "human") }
	u1, u2, u3, u4, u5, u6, u7, u8 := u(), u(), u(), u(), u(), u(), u(), u()
	c.vote(id, u1, "like", "like", inside, inside)                              // in
	c.vote(id, u1, "credibility", "credible", now, now)                         // in (same user)
	c.vote(id, u2, "like", "dislike", outside, outside)                         // out
	c.vote(id, u3, "credibility", "not_credible", outside, now.Add(-time.Hour)) // changed 1 h ago: in
	c.comment(id, u1, "visible", now.Add(-time.Hour))                           // in (u1 again)
	c.comment(id, u4, "folded", now.Add(-time.Hour))                            // folded: out
	c.comment(id, u5, "visible", outside)                                       // out
	c.evidence(id, u6, "active", inside)                                        // in, and new evidence
	c.evidence(id, u7, "folded", now.Add(-time.Hour))                           // folded: out
	c.evidence(id, u8, "active", outside)                                       // out
	c.evidence(id, u1, "active", now)                                           // u1 again, new evidence
	c.bind(id)
	c.bind(id)
	want := counts{Sources: 2, Participants: 3, Evidence: 2} // u1, u3, u6
	g := e.engine(e.rdb)
	pages := PageCache{Redis: e.rdb, NS: e.n}
	pages.Forget(ctx, id)

	all := func(label string, want counts) {
		t.Helper()
		_, hot := getHot(t, e.engine(nil), "") // this claim is not in the ZSET: the PostgreSQL list (E35)
		require.Equal(t, want, countsOf(t, find(t, hot.Items, id)), "%s: hot list", label)
		_, hot = getHot(t, e.engine(nil), "?verdict_filter=open")
		require.Equal(t, want, countsOf(t, find(t, hot.Items, id)), "%s: filtered hot list from PostgreSQL", label)
		h := &harness{t: t, pool: e.pool, e: g}
		_, p := h.search(url.Values{"q": {m}})
		require.Equal(t, want, countsOf(t, find(t, p.Items, id)), "%s: keyword search", label)
		guest := h.detail("", id)
		require.Equal(t, want, countsOf(t, guest.Claim), "%s: getClaim as a guest", label)
		require.Equal(t, want.Sources, *guest.SourcesCount, "%s: ClaimDetail.sources_count is the same number", label)
		require.Equal(t, want, countsOf(t, h.detail(u2, id).Claim), "%s: getClaim logged in", label)
		r := LookupReader{Pool: e.pool, Counts: SummaryCounts{Pool: e.pool, Redis: e.rdb, NS: e.n, Clock: e.clk, Votes: votesAdapter{}}}
		ex, err := r.Summaries(ctx, []string{id}, 3)
		require.NoError(t, err)
		require.Equal(t, want, countsOf(t, find(t, ex, id)), "%s: lookup exact", label)
		cands, err := r.Similar(ctx, lookup.SimilarQuery{TitleChunks: []string{"今日计数测试说法 " + m}, Threshold: 0.3, Limit: 5})
		require.NoError(t, err)
		var sims []oapi.ClaimSummary
		for _, cd := range cands {
			sims = append(sims, cd.Claim)
		}
		require.Equal(t, want, countsOf(t, find(t, sims, id)), "%s: lookup related", label)
	}
	all("now", want)

	if e.rdb != nil { // the Redis paths of the hot list (hotRows, and the Redis branch of hotFiltered) fill them too
		key := HotKey(e.n)
		require.NoError(t, e.rdb.ZAdd(ctx, key, goredis.Z{Score: listScore + 1000, Member: id}).Err())
		t.Cleanup(func() { _ = e.rdb.ZRem(context.Background(), key, id).Err() })
		for _, q := range []string{"", "?verdict_filter=open"} {
			w, hot := getHot(t, g, q)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, want, countsOf(t, find(t, hot.Items, id)), "hot list from Redis %q", q)
		}
	}

	// two seconds later u1's like and u6's evidence have left the window; u1 still commented an hour ago
	e.clk.Advance(2 * time.Second)
	if e.rdb != nil {
		_, p := (&harness{t: t, pool: e.pool, e: g}).search(url.Values{"q": {m}})
		require.Equal(t, want, countsOf(t, find(t, p.Items, id)), "a cached entry is served until a write or its TTL")
	}
	pages.Forget(ctx, id)
	all("2 s later", counts{Sources: 2, Participants: 2, Evidence: 1})

	// the author of a folded claim sees the same numbers (guests get 404 for it, as before)
	e.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, id)
	pages.Forget(ctx, id)
	h := &harness{t: t, pool: e.pool, e: g}
	require.Equal(t, counts{Sources: 2, Participants: 2, Evidence: 1}, countsOf(t, h.detail(e.user, id).Claim), "folded, author")
	require.Equal(t, http.StatusNotFound, h.get("", "/api/v1/claims/"+id).Code)
}

// TestFR_CL_1_SummaryCountsQueryPerCount_Integration (CI-C-010): the counts of a whole page cost a fixed number of
// queries (sources, recent evidence, the claim module's participants, module vote's voters), not one per row; a
// second read of the same page is answered from Redis, and a write's PageCache.Forget makes the next read count again.
func TestFR_CL_1_SummaryCountsQueryPerCount_Integration(t *testing.T) {
	testenv.PG(t) // migrates, or skips without YT_TEST_PG_DSN
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	tr := &namedQueries{}
	cfg.ConnConfig.Tracer = tr
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	e := newHotEnv(t, 0)
	c := countsEnv{e}
	ctx := context.Background()
	var items []oapi.ClaimSummary
	for range 6 {
		id := testenv.NewClaim(t, e.pool, e.user, false).ID
		c.comment(id, testenv.NewUser(t, e.pool, "human"), "visible", e.clk.Now())
		items = append(items, oapi.ClaimSummary{Id: id})
	}
	sc := SummaryCounts{Pool: pool, Clock: e.clk, Votes: votesAdapter{}, Log: logging.NewTo(io.Discard, "api-server", "error")}
	tr.n.Store(0)
	require.NoError(t, sc.Fill(ctx, items))
	require.EqualValues(t, 4, tr.n.Load(), "six claims, four queries")
	for _, it := range items {
		require.Equal(t, counts{0, 1, 0}, countsOf(t, it))
	}
	tr.n.Store(0)
	require.NoError(t, sc.Fill(ctx, items[:1]))
	require.EqualValues(t, 4, tr.n.Load(), "one claim, the same four")

	if e.rdb == nil {
		return
	}
	sc.Redis, sc.NS = e.rdb, e.n
	for _, it := range items {
		PageCache{Redis: e.rdb, NS: e.n}.Forget(ctx, it.Id)
	}
	require.NoError(t, sc.Fill(ctx, items))
	tr.n.Store(0)
	fresh := make([]oapi.ClaimSummary, len(items))
	for i, it := range items {
		fresh[i] = oapi.ClaimSummary{Id: it.Id}
	}
	require.NoError(t, sc.Fill(ctx, fresh))
	require.EqualValues(t, 0, tr.n.Load(), "the second read comes from Redis")
	require.Equal(t, counts{0, 1, 0}, countsOf(t, fresh[0]))

	c.comment(items[0].Id, testenv.NewUser(t, e.pool, "human"), "visible", e.clk.Now())
	PageCache{Redis: e.rdb, NS: e.n}.Forget(ctx, items[0].Id) // what createComment does after its commit
	tr.n.Store(0)
	require.NoError(t, sc.Fill(ctx, fresh))
	require.EqualValues(t, 4, tr.n.Load(), "only the forgotten claim is counted again")
	require.Equal(t, counts{0, 2, 0}, countsOf(t, fresh[0]), "the new comment is visible at once")
	require.Equal(t, counts{0, 1, 0}, countsOf(t, fresh[1]))
}

// TestFR_CL_2_CreateClaimCounts_Integration (CI-C-010 (2)(3)): createClaim answers the counts of a new claim: its own
// binding when it was created from a page, nobody active yet.
func TestFR_CL_2_CreateClaimCounts_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	for _, tc := range []struct {
		body map[string]any
		want counts
	}{
		{map[string]any{"title": "新建说法计数测试 " + marker(), "domain": "health"}, counts{0, 0, 0}},
		{map[string]any{"title": "新建说法计数测试 " + marker(), "domain": "health",
			"source_url": "https://news.example.com/" + marker()}, counts{1, 0, 0}},
	} {
		w := h.create(u, "", tc.body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		schemaCheck(t, "ClaimDetail", w.Body.Bytes())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		require.Equal(t, tc.want, countsOf(t, d.Claim))
		require.Equal(t, tc.want, countsOf(t, h.detail(u, d.Claim.Id).Claim), "getClaim agrees")
	}
}

// namedQueries counts the sqlc queries (their SQL starts with "-- name:") a pool runs.
type namedQueries struct{ n atomic.Int64 }

func (q *namedQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(d.SQL, "-- name:") {
		q.n.Add(1)
	}
	return ctx
}

func (q *namedQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// forgetVotes is the production vote reader that runs onVoters inside the count load (between the cache read and the
// write-back), to let a writer's Forget land in the middle of it.
type forgetVotes struct {
	votesAdapter
	onVoters func()
}

func (v forgetVotes) RecentVoters(ctx context.Context, tx pgx.Tx, claimIDs []string, since time.Time) (map[string][]string, error) {
	if v.onVoters != nil {
		v.onVoters()
	}
	return v.votesAdapter.RecentVoters(ctx, tx, claimIDs, since)
}

// TestFR_CL_1_SummaryCountsCacheEdges_Integration (CI-C-010, NFR-CACHE): Redis down → the counts come from
// PostgreSQL and the read does not fail; a write whose Forget lands while a load is in flight wins: the loaded (now
// old) counts are not written back, so the next read counts again.
func TestFR_CL_1_SummaryCountsCacheEdges_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	c := countsEnv{e}
	ctx := context.Background()
	id := testenv.NewClaim(t, e.pool, e.user, false).ID
	c.comment(id, testenv.NewUser(t, e.pool, "human"), "visible", e.clk.Now())
	c.bind(id)

	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	items := []oapi.ClaimSummary{{Id: id}}
	require.NoError(t, SummaryCounts{Pool: e.pool, Redis: dead, NS: e.n, Clock: e.clk, Votes: votesAdapter{}}.Fill(ctx, items))
	require.Equal(t, counts{1, 1, 0}, countsOf(t, items[0]), "Redis down: PostgreSQL answers")

	if e.rdb == nil {
		return
	}
	pages := PageCache{Redis: e.rdb, NS: e.n}
	pages.Forget(ctx, id)
	sc := SummaryCounts{Pool: e.pool, Redis: e.rdb, NS: e.n, Clock: e.clk,
		Votes: forgetVotes{onVoters: func() { pages.Forget(ctx, id) }}}
	items = []oapi.ClaimSummary{{Id: id}}
	require.NoError(t, sc.Fill(ctx, items))
	require.Equal(t, counts{1, 1, 0}, countsOf(t, items[0]))
	n, err := e.rdb.Exists(ctx, CountsKey(e.n, id)).Result()
	require.NoError(t, err)
	require.Zero(t, n, "a load that raced a Forget is not stored")

	sc.Votes = votesAdapter{}
	require.NoError(t, sc.Fill(ctx, []oapi.ClaimSummary{{Id: id}}))
	n, err = e.rdb.Exists(ctx, CountsKey(e.n, id)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "a load without a write in between is stored")
}

// TestFR_CL_1_SummaryCountsPoolOfTwo_Integration (AGENTS.md §8): 12 concurrent reads of the hot list (filtered and
// not, PostgreSQL and Redis paths) and of search, each filling the counts in its own read transaction after the
// list's, all answer on a pool of 2 connections (no read holds a transaction while it takes a second connection).
func TestFR_CL_1_SummaryCountsPoolOfTwo_Integration(t *testing.T) {
	e := newHotEnv(t, 2)
	m := marker()
	e.stateClaim("no_verdict", "并发计数测试 "+m, listScore+10)
	h := &harness{t: t, pool: e.pool, e: e.engine(e.rdb)}
	engines := []*gin.Engine{e.engine(nil), e.engine(e.rdb)}
	codes := make(chan int, 12)
	for i := range 12 {
		go func() {
			var w *httptest.ResponseRecorder
			switch i % 3 {
			case 0:
				w, _ = getHot(t, engines[i%2], "?verdict_filter=open")
			case 1:
				w, _ = getHot(t, engines[i%2], "")
			default:
				req := httptest.NewRequest(http.MethodGet, "/api/v1/claims?q="+m, nil)
				w = httptest.NewRecorder()
				h.e.ServeHTTP(w, req)
			}
			codes <- w.Code
		}()
	}
	timeout := time.After(20 * time.Second)
	for range 12 {
		select {
		case code := <-codes:
			require.Equal(t, http.StatusOK, code)
		case <-timeout:
			t.Fatal("reads did not finish: a read holds a connection while it waits for another")
		}
	}
}

// TestFR_CL_2_VerdictFilterHandler_Integration (CI-C-010 (1)): through the handler, verdict_filter combines with
// domain, and with Elasticsearch down the pg_trgm fallback applies the same filter.
func TestFR_CL_2_VerdictFilterHandler_Integration(t *testing.T) {
	e := newHotEnv(t, 0)
	m := marker()
	provHealth := e.stateClaim("provisional", "领域筛选测试 "+m, 0) // testenv claims are in health
	provOther := e.stateClaim("provisional", "领域筛选测试二 "+m, 0)
	e.exec(`UPDATE claims SET domain = 'finance' WHERE id = $1`, provOther)
	openHealth := e.stateClaim("no_verdict", "领域筛选测试三 "+m, 0)

	h := newHarness(t, 0, nil)
	_, p := h.search(url.Values{"q": {m}, "verdict_filter": {"provisional"}, "domain": {"health"}})
	require.Equal(t, []string{provHealth}, ids2(p.Items))
	require.Equal(t, 1, *p.Total)

	dead, err := NewESClient("http://127.0.0.1:1")
	require.NoError(t, err)
	h = newHarness(t, 0, ESSearcher{ES: dead, Alias: "unused", Pool: e.pool})
	w, p := h.search(url.Values{"q": {m}, "verdict_filter": {"open"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{openHealth}, ids2(p.Items), "ES down: pg_trgm with the same filter")
	require.Equal(t, 1, *p.Total)
}

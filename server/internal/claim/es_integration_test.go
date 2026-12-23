//go:build integration

package claim

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// testESIndex returns an ESIndex on a fresh alias of the test namespace (<ns>_yt_claims_t<ulid>), and deletes every
// index behind it at the end. Skips when YT_TEST_ES_URL is not set (CI has no Elasticsearch).
func testESIndex(t *testing.T) ESIndex {
	t.Helper()
	u := os.Getenv("YT_TEST_ES_URL")
	if u == "" {
		t.Skip("YT_TEST_ES_URL not set")
	}
	es, err := NewESClient(u)
	require.NoError(t, err)
	x := ESIndex{ES: es, Alias: ClaimsAlias(ns.NS(os.Getenv("YT_NS"))) + "_t" + strings.ToLower(ids.NewULID())}
	t.Cleanup(func() { dropTestIndex(t, x) })
	return x
}

func dropTestIndex(t *testing.T, x ESIndex) {
	ctx := context.Background()
	targets, err := x.AliasTargets(ctx)
	require.NoError(t, err)
	for _, name := range append(targets, x.initialIndex()) {
		err := x.ES.do(ctx, http.MethodDelete, "/"+name, nil, "", nil)
		if err != nil && esErrType(err) != "index_not_found_exception" {
			t.Errorf("drop %s: %v", name, err)
		}
	}
}

// insertClaim adds a normal claim with title in domain; returns its id.
func insertClaim(t *testing.T, pool *pgxpool.Pool, title, domain string) string {
	t.Helper()
	creator := testenv.NewUser(t, pool, "human")
	id := ids.NewULID()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO claims (id, title, domain, creator_id) VALUES ($1, $2, $3::yt_domain, $4)`, id, title, domain, creator)
	require.NoError(t, err)
	return id
}

func indexIDs(t *testing.T, x ESIndex, pool *pgxpool.Pool, idList ...string) {
	t.Helper()
	ctx := context.Background()
	var docs []IndexDoc
	for _, id := range idList {
		d, err := IndexDocByID(ctx, pool, id)
		require.NoError(t, err)
		docs = append(docs, d)
	}
	_, err := x.Index(ctx, docs)
	require.NoError(t, err)
	require.NoError(t, x.ES.do(ctx, http.MethodPost, "/"+x.Alias+"/_refresh", nil, "", nil))
}

func itemIDs(r SearchResult) []string {
	out := make([]string, 0, len(r.Items))
	for _, it := range r.Items {
		out = append(out, it.Id)
	}
	return out
}

// TestNfrEs_ChineseAnalyzer_Integration: the claims index cuts Chinese titles into words with IK (a standard analyzer
// would give single characters).
func TestNfrEs_ChineseAnalyzer_Integration(t *testing.T) {
	x := testESIndex(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	require.NoError(t, x.EnsureAlias(ctx), "a second call changes nothing")

	var out struct {
		Tokens []struct {
			Token string `json:"token"`
		} `json:"tokens"`
	}
	for _, a := range []struct{ analyzer, field string }{{"", "title"}, {"ik_smart", ""}} {
		body := map[string]any{"text": "新冠疫苗会导致不孕不育"}
		if a.field != "" {
			body["field"] = a.field
		} else {
			body["analyzer"] = a.analyzer
		}
		require.NoError(t, x.ES.doJSON(ctx, http.MethodPost, "/"+x.Alias+"/_analyze", body, &out))
		var toks []string
		for _, tk := range out.Tokens {
			toks = append(toks, tk.Token)
		}
		require.Contains(t, toks, "疫苗", "IK word, not single characters (%v)", toks)
		t.Logf("%s%s: %v", a.field, a.analyzer, toks)
	}
}

// TestNfrEs_SearchChineseWords_Integration: words of a claim in another order and with other words between them find
// it in ES; the rows come from PostgreSQL (counts, domain filter, folded claims left out). The pg_trgm result for the
// same query is logged for the comparison in the journal.
func TestNfrEs_SearchChineseWords_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))

	tag := strings.ToLower(ids.NewULID()[18:]) // keeps the claims of this run apart from other data
	lemon := insertClaim(t, pool, "每天喝柠檬水可以治愈癌症 "+tag, "health")
	lemon2 := insertClaim(t, pool, "柠檬水能预防癌症吗 "+tag, "livelihood")
	other := insertClaim(t, pool, "5G 基站会传播病毒 "+tag, "technology")
	folded := insertClaim(t, pool, "柠檬水治愈癌症的偏方 "+tag, "health")
	indexIDs(t, x, pool, lemon, lemon2, other, folded)
	_, err := pool.Exec(ctx, `UPDATE claims SET vote_count = 42 WHERE id = $1`, lemon)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'folded', version = version + 1, updated_at = now() WHERE id = $1`, folded)
	require.NoError(t, err) // not re-indexed yet: hydration must still leave it out

	s := ESSearcher{ES: x.ES, Alias: x.Alias, Pool: pool}
	q := SearchQuery{Q: "癌症 柠檬水 " + tag, Page: 1, PageSize: 50}
	r, err := s.Search(ctx, q)
	require.NoError(t, err)
	got := itemIDs(r)
	require.Contains(t, got, lemon)
	require.Contains(t, got, lemon2)
	require.NotContains(t, got, other)
	require.NotContains(t, got, folded, "folded in PostgreSQL: not shown even before the index knows")
	for _, it := range r.Items {
		if it.Id == lemon {
			require.Equal(t, 42, it.VoteCount, "counts come from PostgreSQL, not from the index")
		}
	}

	health := "health"
	q.Domain = &health
	r, err = s.Search(ctx, q)
	require.NoError(t, err)
	require.Equal(t, []string{lemon}, itemIDs(r), "domain filter")

	// The comparison for the journal: the same words without the tag, ES against pg_trgm (threshold 0.3, the seed).
	// Does each searcher find the two lemon claims, and does it bring the unrelated one?
	for _, words := range []string{"癌症 柠檬水", "柠檬水治愈癌症", "喝柠檬水 治癌"} {
		e, err := s.Search(ctx, SearchQuery{Q: words, Page: 1, PageSize: 50})
		require.NoError(t, err)
		p, err := PGSearcher{Pool: pool}.Search(ctx, SearchQuery{Q: words, Page: 1, PageSize: 50, Threshold: 0.3})
		require.NoError(t, err)
		has := func(r SearchResult, id string) bool { return slices.Contains(itemIDs(r), id) }
		t.Logf("compare %q: ES lemon=%v lemon2=%v other=%v; pg_trgm lemon=%v lemon2=%v other=%v", words,
			has(e, lemon), has(e, lemon2), has(e, other), has(p, lemon), has(p, lemon2), has(p, other))
	}
}

// TestNfrEs_ExternalVersionRejectsStale_Integration: a document with an older claims.version never replaces a newer
// one (a slow rebuild or a redelivered event), and the same version again is a no-op.
func TestNfrEs_ExternalVersionRejectsStale_Integration(t *testing.T) {
	x := testESIndex(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	id := ids.NewULID()
	v2 := IndexDoc{ID: id, Title: "版本测试说法", Domain: "health", Status: "folded", VerdictState: "no_verdict",
		CreatedAt: time.Now().UTC(), Version: 2}
	r, err := x.Index(ctx, []IndexDoc{v2})
	require.NoError(t, err)
	require.Equal(t, BulkResult{Written: 1}, r)

	v1 := v2
	v1.Status, v1.Version = "normal", 1
	r, err = x.Index(ctx, []IndexDoc{v1, v2})
	require.NoError(t, err)
	require.Equal(t, BulkResult{Stale: 2}, r, "older and equal versions are refused")

	var doc struct {
		Version int64    `json:"_version"`
		Source  IndexDoc `json:"_source"`
	}
	require.NoError(t, x.ES.doJSON(ctx, http.MethodGet, "/"+x.Alias+"/_doc/"+id, nil, &doc))
	require.EqualValues(t, 2, doc.Version)
	require.Equal(t, "folded", doc.Source.Status)
}

// TestNfrEs_RequireAlias_Integration: writing without the alias is an error, not an auto-created index with a guessed
// mapping.
func TestNfrEs_RequireAlias_Integration(t *testing.T) {
	x := testESIndex(t)
	_, err := x.Index(context.Background(), []IndexDoc{{ID: ids.NewULID(), Title: "无别名", Domain: "health",
		Status: "normal", VerdictState: "no_verdict", CreatedAt: time.Now(), Version: 1}})
	require.Error(t, err)
	var exists bool
	err = x.ES.do(context.Background(), http.MethodHead, "/"+x.Alias, nil, "", nil)
	exists = err == nil
	require.False(t, exists, "no index was created under the alias name")
}

// TestNfrEs_RebuildFromPostgres_Integration: the index is rebuilt from PostgreSQL into a new concrete index, the alias
// moves in one step, the old index is deleted, and every claim is searchable again. Twice in a row works the same.
func TestNfrEs_RebuildFromPostgres_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx)) // the v1 index, empty: as if ES had lost its data

	tag := strings.ToLower(ids.NewULID()[18:])
	a := insertClaim(t, pool, "重建索引测试 吃大蒜能防新冠 "+tag, "health")
	var before int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM claims`).Scan(&before))

	for run := 1; run <= 2; run++ {
		old, err := x.AliasTargets(ctx)
		require.NoError(t, err)
		st, err := x.Rebuild(ctx, pool, time.Now().Add(time.Duration(run)*time.Millisecond))
		require.NoError(t, err)
		require.GreaterOrEqual(t, int64(st.Loaded), before, "every claim of PostgreSQL loaded")
		require.GreaterOrEqual(t, st.ESClaims, before)
		require.Equal(t, old, st.Removed, "the indices behind the alias before are deleted")
		now, err := x.AliasTargets(ctx)
		require.NoError(t, err)
		require.Equal(t, []string{st.Index}, now, "the alias points at the new index only")

		r, err := ESSearcher{ES: x.ES, Alias: x.Alias, Pool: pool}.Search(ctx,
			SearchQuery{Q: "大蒜 新冠 " + tag, Page: 1, PageSize: 20})
		require.NoError(t, err)
		require.Contains(t, itemIDs(r), a, "run %d", run)
	}
}

// TestNfrEs_RebuildCatchUp_Integration: a claim created after the bulk load read its rows (while the indexer still
// wrote to the old index) is written to the new index by the catch-up pass after the alias swap.
func TestNfrEs_RebuildCatchUp_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	changed := insertClaim(t, pool, "追平测试 喝醋能软化血管 "+strings.ToLower(ids.NewULID()[18:]), "health")
	indexIDs(t, x, pool, changed) // in the old index at version 1, and loaded into the new one at version 1
	var late string
	x.afterLoad = func() {
		late = insertClaim(t, pool, "追平测试 吃辣椒能防感冒 "+strings.ToLower(ids.NewULID()[18:]), "health")
		// an existing claim is folded during the rebuild; the indexer writes version 2 through the alias, which
		// still points at the OLD index
		_, err := pool.Exec(ctx, `UPDATE claims SET status = 'folded', version = version + 1, updated_at = now() WHERE id = $1`, changed)
		require.NoError(t, err)
		indexIDs(t, x, pool, changed)
	}
	st, err := x.Rebuild(ctx, pool, time.Now())
	require.NoError(t, err)
	require.GreaterOrEqual(t, st.CaughtUp, 2, "the new claim and the folded one")
	var doc struct {
		Found   bool     `json:"found"`
		Version int64    `json:"_version"`
		Source  IndexDoc `json:"_source"`
	}
	require.NoError(t, x.ES.doJSON(ctx, http.MethodGet, "/"+x.Alias+"/_doc/"+late, nil, &doc))
	require.True(t, doc.Found, "created during the rebuild: in the new index")
	require.NoError(t, x.ES.doJSON(ctx, http.MethodGet, "/"+x.Alias+"/_doc/"+changed, nil, &doc))
	require.EqualValues(t, 2, doc.Version, "the fold written to the old index is not lost")
	require.Equal(t, "folded", doc.Source.Status)
}

// TestNfrEs_RebuildRacesEnsureAlias_Integration: on an empty cluster the indexer creates <alias>_v1 with the alias
// while a rebuild loads (first deploy). After the rebuild the alias points at the new index only, v1 is deleted, and
// writes through the alias work (review finding 1: an alias on two indices has no write index).
func TestNfrEs_RebuildRacesEnsureAlias_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	id := insertClaim(t, pool, "别名竞争测试 每天跑步伤膝盖 "+strings.ToLower(ids.NewULID()[18:]), "health")
	x.afterLoad = func() {
		require.NoError(t, x.EnsureAlias(ctx))
		indexIDs(t, x, pool, id)
	}
	st, err := x.Rebuild(ctx, pool, time.Now())
	require.NoError(t, err)
	require.Equal(t, []string{x.initialIndex()}, st.Removed)
	targets, err := x.AliasTargets(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{st.Index}, targets)
	d, err := IndexDocByID(ctx, pool, id)
	require.NoError(t, err)
	d.Version++
	_, err = x.Index(ctx, []IndexDoc{d})
	require.NoError(t, err, "the alias has a write index")
}

// TestNfrEs_RebuildRemovesLeftovers_Integration: an index of an earlier rebuild that failed after its swap (no longer
// behind the alias) is deleted by the next rebuild.
func TestNfrEs_RebuildRemovesLeftovers_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	orphan := x.Alias + "_v1000"
	require.NoError(t, x.createIndex(ctx, orphan, false))
	st, err := x.Rebuild(ctx, pool, time.Now())
	require.NoError(t, err)
	require.ElementsMatch(t, []string{orphan, x.initialIndex()}, st.Removed)
}

// TestNfrEs_E36_SearchThroughHandler_Integration: GET /claims answers from ES when it is up, from pg_trgm when the
// ES address is dead, with the same contract shape.
func TestNfrEs_E36_SearchThroughHandler_Integration(t *testing.T) {
	x := testESIndex(t)
	pool := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	tag := strings.ToLower(ids.NewULID()[18:])
	id := insertClaim(t, pool, "多喝热水能杀死病毒 "+tag, "health")
	indexIDs(t, x, pool, id)

	h := newHarness(t, 0, ESSearcher{ES: x.ES, Alias: x.Alias, Pool: pool})
	w, p := h.search(url.Values{"q": {"病毒 热水 " + tag}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, p.Items, 1, "ES: words in another order")
	require.Equal(t, id, p.Items[0].Id)

	dead, err := NewESClient("http://127.0.0.1:1")
	require.NoError(t, err)
	h = newHarness(t, 0, ESSearcher{ES: dead, Alias: x.Alias, Pool: pool})
	w, p = h.search(url.Values{"q": {"多喝热水能杀死病毒 " + tag}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, itemIDs(SearchResult{Items: p.Items}), id, "ES down: pg_trgm answers")
}

// TestNfrEs_ConcurrentSearchPoolOfTwo_Integration: 12 concurrent ES searches on a pool of 2 connections all answer
// (hydration takes one connection and holds no transaction, AGENTS.md §8).
func TestNfrEs_ConcurrentSearchPoolOfTwo_Integration(t *testing.T) {
	x := testESIndex(t)
	base := testenv.PG(t)
	ctx := context.Background()
	require.NoError(t, x.EnsureAlias(ctx))
	tag := strings.ToLower(ids.NewULID()[18:])
	id := insertClaim(t, base, "并发搜索测试 量子水能治病 "+tag, "health")
	indexIDs(t, x, base, id)

	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	s := ESSearcher{ES: x.ES, Alias: x.Alias, Pool: pool, Timeout: 5 * time.Second}

	var wg sync.WaitGroup
	errs := make([]error, 12)
	found := make([]bool, 12)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := s.Search(ctx, SearchQuery{Q: "量子水 " + tag, Page: 1, PageSize: 20})
			errs[i] = err
			found[i] = len(r.Items) == 1 && r.Items[0].Id == id
		}(i)
	}
	wg.Wait()
	for i := range errs {
		require.NoError(t, errs[i])
		require.True(t, found[i])
	}

}

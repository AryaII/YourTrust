//go:build integration

package main

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-PL-5 bindClaimSource on the production wiring (wire): the confirm is written by module claim and read back by
// lookupClaims through claim.LookupReader and the Redis cache of bindings.

func (l *lookupEnv) token(userID string) string {
	l.t.Helper()
	pair, err := (&account.Tokens{Secret: []byte(testSecret), Clock: clock.Real{}}).Issue(userID, "human", 0, time.Hour)
	require.NoError(l.t, err)
	return "Bearer " + pair.Access
}

// TestFR_PL_5_BindThenLookup_Integration: a page that was looked up (a "related" answer, cached as an empty binding
// list) shows the claim as an exact match right after the user confirms it, whichever way the page URL is written.
// Before the confirm the candidate is only a suggestion and the page is not among the claim's sources (FR-PL-5).
func TestFR_PL_5_BindThenLookup_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	title := "网传某地自来水含有致癌物 " + m
	c := l.claim(title, 1, false)
	page := "https://news.example.com/bind/" + m
	n, err := lookup.NormalizeURL(page, nil)
	require.NoError(t, err)
	ctx := context.Background()

	r := l.lookup(map[string]any{"url": page, "title": title})
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	require.Contains(t, candidateIDs(r.Candidates), c)
	if l.rdb != nil {
		exists, err := l.rdb.Exists(ctx, lookup.CacheKey(l.ns, n.URLHash)).Result()
		require.NoError(t, err)
		require.Equal(t, int64(1), exists, "the empty binding list is cached")
	}
	var sources int
	require.NoError(t, l.pool.QueryRow(ctx, `SELECT count(*) FROM claim_sources WHERE claim_id = $1`, c).Scan(&sources))
	require.Zero(t, sources, "a candidate is not a source until the user confirms it")

	w := l.post("/api/v1/claims/"+c+"/sources",
		map[string]any{"url": "https://www.news.example.com/bind/" + m + "/?spm=1#x", "via": "manual", "candidate_rank": 1}, l.token(l.user))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	r = l.lookup(map[string]any{"url": page, "title": title})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType, "the binding is visible at once")
	require.Equal(t, []string{c}, claimIDs(r.Exact))
}

// TestFR_PL_5_E27_RaceThenLookup_Integration: several users confirming the same pair at once all get 200, one row
// is stored, and each of them finds the claim on their next lookup, although the URL was cached as unbound.
func TestFR_PL_5_E27_RaceThenLookup_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	m := marker()
	c := l.claim("竞态绑定说法 "+m, 1, false)
	page := "https://news.example.com/race/" + m
	require.Equal(t, oapi.LookupResponseResultTypeNone, l.lookup(map[string]any{"url": page}).ResultType)

	tokens := make([]string, 8)
	for i := range tokens {
		tokens[i] = l.token(testenv.NewUser(t, l.pool, "human"))
	}
	var wg sync.WaitGroup
	for _, tk := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := l.post("/api/v1/claims/"+c+"/sources", map[string]any{"url": page, "via": "manual"}, tk)
			if w.Code != http.StatusOK {
				t.Errorf("status %d: %s", w.Code, w.Body.String())
				return
			}
			if r := l.lookup(map[string]any{"url": page}); r.ResultType != oapi.LookupResponseResultTypeExact {
				t.Errorf("a confirmer's next lookup is %s", r.ResultType)
			}
		}()
	}
	wg.Wait()
	var sources int
	require.NoError(t, l.pool.QueryRow(context.Background(), `SELECT count(*) FROM claim_sources WHERE claim_id = $1`, c).Scan(&sources))
	require.Equal(t, 1, sources)
}

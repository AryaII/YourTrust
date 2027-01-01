//go:build integration

package claim

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// slowFallback replaces the service's searcher: ES always fails, and every pg_trgm search holds its connection for
// sleep before SearchClaims (a statement as slow as one on a large table).
func slowFallback(sleep, stmt time.Duration, gate chan struct{}) func(s *Service) {
	return func(s *Service) {
		s.Search = FallbackSearcher{
			Primary: failingSearcher{},
			Fallback: PGSearcher{Pool: s.Pool, StatementTimeout: stmt, beforeSearch: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "SELECT pg_sleep($1)", sleep.Seconds())
				return err
			}},
			Breaker: &Breaker{Clock: s.Clock}, Gate: gate,
		}
	}
}

// getCtx sends a guest GET with ctx.
func (h *harness) getCtx(ctx context.Context, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

// TestNfrPerf_SearchFallbackKeepsPoolForOtherRoutes_Integration (CI-O-016): ES is down and every pg_trgm search holds
// a connection for 0.8 s. 40 guests search in a loop on a pool of 8 connections; meanwhile 12 getClaim and 12
// newest-claims requests, each with a 2 s deadline, all answer 200, because at most MaxFallbackSearches searches hold a
// connection. The searches answer 200 or 503 (with Retry-After: 1, CI-B-035 (1)), nothing else. Without the gate the searches held all
// 8 connections and the other requests failed at their deadline (statement timeout 5 s here, so a slow machine does not cut the searches) (checked by hand with Gate nil, see the PR).
func TestNfrPerf_SearchFallbackKeepsPoolForOtherRoutes_Integration(t *testing.T) {
	h := newHarnessWith(t, 8, nil, nil, slowFallback(800*time.Millisecond, 5*time.Second, NewFallbackGate(MaxFallbackSearches)))
	u := h.user()
	claims := make([]string, 12)
	for i := range claims {
		claims[i] = testenv.NewClaim(t, h.pool, u, false).ID
	}

	stop := make(chan struct{})
	var searchWG sync.WaitGroup
	var mu sync.Mutex
	searchCodes := map[int]int{}
	retryAfter := map[string]int{}
	for i := 0; i < 40; i++ {
		searchWG.Add(1)
		go func(i int) {
			defer searchWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				w := h.getCtx(ctx, "/api/v1/claims?"+url.Values{"q": {fmt.Sprintf("疫苗 %d", i)}}.Encode())
				cancel()
				mu.Lock()
				searchCodes[w.Code]++
				if w.Code == http.StatusServiceUnavailable {
					retryAfter[w.Header().Get("Retry-After")]++
				}
				mu.Unlock()
				if w.Code == http.StatusServiceUnavailable {
					time.Sleep(20 * time.Millisecond)
				}
			}
		}(i)
	}
	time.Sleep(300 * time.Millisecond) // the searches are in the fallback now

	var otherWG sync.WaitGroup
	otherCodes := map[string]int{}
	var took []time.Duration
	for i, id := range claims {
		for _, path := range []string{"/api/v1/claims/" + id, fmt.Sprintf("/api/v1/claims?page=%d", i%3+1)} {
			otherWG.Add(1)
			go func(path string) {
				defer otherWG.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				start := time.Now()
				w := h.getCtx(ctx, path)
				mu.Lock()
				otherCodes[fmt.Sprintf("%d", w.Code)]++
				took = append(took, time.Since(start))
				mu.Unlock()
			}(path)
		}
	}
	otherWG.Wait()
	time.Sleep(time.Second) // a full round of slow searches after the others
	close(stop)
	searchWG.Wait()

	sort.Slice(took, func(a, b int) bool { return took[a] < took[b] })
	t.Logf("other routes while searches are slow: codes %v, median %v, max %v; searches: codes %v",
		otherCodes, took[len(took)/2], took[len(took)-1], searchCodes)
	require.Equal(t, map[string]int{"200": 24}, otherCodes, "getClaim and the newest list starved behind the searches")
	require.Positive(t, searchCodes[http.StatusOK], "the fallback still answers searches")
	require.Positive(t, searchCodes[http.StatusServiceUnavailable], "searches beyond the bound are refused")
	for code := range searchCodes {
		require.Contains(t, []int{http.StatusOK, http.StatusServiceUnavailable}, code, "only 200 and 503 (no 429: the bound is not a rate limit): %v", searchCodes)
	}
	require.Equal(t, map[string]int{"1": searchCodes[http.StatusServiceUnavailable]}, retryAfter)
}

// TestNfrPerf_SearchFallbackStatementTimeout_Integration (CI-O-016): PostgreSQL cancels a fallback statement after
// PGSearcher.StatementTimeout; the search answers 503 with Retry-After, and the timeout does not stay on the pooled
// connection (a pool of 1, so the next request gets the same one).
func TestNfrPerf_SearchFallbackStatementTimeout_Integration(t *testing.T) {
	h := newHarnessWith(t, 1, nil, nil, slowFallback(2*time.Second, 100*time.Millisecond, NewFallbackGate(MaxFallbackSearches)))
	start := time.Now()
	w, _ := h.search(url.Values{"q": {"疫苗"}})
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), `"SERVICE_UNAVAILABLE"`)
	require.Less(t, time.Since(start), 1500*time.Millisecond, "cut off by statement_timeout, not by the 2 s sleep")

	var st string
	require.NoError(t, h.pool.QueryRow(context.Background(), "SHOW statement_timeout").Scan(&st))
	require.NotEqual(t, "100ms", st, "statement_timeout is transaction-local")
	w, _ = h.search(url.Values{})
	require.Equal(t, http.StatusOK, w.Code, "the connection is usable again: %s", w.Body.String())
}

// TestNfrPerf_SearchTotalFromThePage_Integration (CI-O-016): the pg_trgm page carries its total (count(*) OVER ()),
// and a page beyond the last match still reports the total (CountSearchClaims).
func TestNfrPerf_SearchTotalFromThePage_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	m := marker()
	for i := 0; i < 3; i++ {
		w := h.create(u, "", map[string]any{"title": fmt.Sprintf("合计测试说法 %s 第%d条", m, i), "domain": "other"})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	w, p := h.search(url.Values{"q": {m}, "page_size": {"2"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, p.Items, 2)
	require.Equal(t, 3, *p.Total)
	require.True(t, p.HasMore)

	w, p = h.search(url.Values{"q": {m}, "page_size": {"2"}, "page": {"2"}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, p.Items, 1)
	require.Equal(t, 3, *p.Total)
	require.False(t, p.HasMore)

	w, p = h.search(url.Values{"q": {m}, "page_size": {"2"}, "page": {"5"}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, p.Items)
	require.Equal(t, 3, *p.Total, "beyond the last match the total still comes")

	w, p = h.search(url.Values{"q": {marker()}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, p.Items)
	require.Equal(t, 0, *p.Total)
}

package claim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// TestNfrEs_BreakerSkipsPrimaryDuringCooldown: after ES failed once, searches go straight to PostgreSQL until the
// cooldown is over; then ES is asked again.
func TestNfrEs_BreakerSkipsPrimaryDuringCooldown(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	es := &fakeSearcher{err: errors.New("es down")}
	pg := &fakeSearcher{res: SearchResult{Total: 1}}
	f := FallbackSearcher{Primary: es, Fallback: pg, Breaker: &Breaker{Clock: clk, Cooldown: 10 * time.Second}}
	q := SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}

	for i := 0; i < 5; i++ {
		r, err := f.Search(context.Background(), q)
		require.NoError(t, err)
		require.EqualValues(t, 1, r.Total)
	}
	require.Equal(t, 1, es.calls, "only the first search asks the failed ES")
	require.Equal(t, 5, pg.calls)

	clk.Advance(10 * time.Second)
	es.err, es.res = nil, SearchResult{Total: 7}
	r, err := f.Search(context.Background(), q)
	require.NoError(t, err)
	require.EqualValues(t, 7, r.Total, "after the cooldown ES answers again")
	require.Equal(t, 2, es.calls)
}

// TestNfrEs_NotApplicableDoesNotTrip: a query ES does not handle (empty, one character) goes to PostgreSQL and does
// not open the breaker for the next real query.
func TestNfrEs_NotApplicableDoesNotTrip(t *testing.T) {
	clk := clock.NewFake(time.Now())
	es := &fakeSearcher{err: ErrSearchNotApplicable}
	pg := &fakeSearcher{res: SearchResult{Total: 3}}
	f := FallbackSearcher{Primary: es, Fallback: pg, Breaker: &Breaker{Clock: clk}}
	_, err := f.Search(context.Background(), SearchQuery{})
	require.NoError(t, err)
	_, err = f.Search(context.Background(), SearchQuery{Q: "疫苗"})
	require.NoError(t, err)
	require.Equal(t, 2, es.calls, "not applicable is not a failure")

	r, err := ESSearcher{}.Search(context.Background(), SearchQuery{Q: "疫", Page: 1, PageSize: 20})
	require.ErrorIs(t, err, ErrSearchNotApplicable, "one character: pg_trgm's substring test, not IK")
	require.Empty(t, r.Items)
	_, err = ESSearcher{}.Search(context.Background(), SearchQuery{Page: 1, PageSize: 20})
	require.ErrorIs(t, err, ErrSearchNotApplicable, "no keyword: newest claims from PostgreSQL")
}

// TestNfrEs_CancelAndDatabaseErrorDoNotTrip: a caller that went away, and a PostgreSQL error while reading the rows of
// the hits, do not turn ES off for everyone (review finding 2).
func TestNfrEs_CancelAndDatabaseErrorDoNotTrip(t *testing.T) {
	clk := clock.NewFake(time.Now())
	pg := &fakeSearcher{res: SearchResult{Total: 3}}
	es := &fakeSearcher{err: context.Canceled}
	f := FallbackSearcher{Primary: es, Fallback: pg, Breaker: &Breaker{Clock: clk}}
	q := SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.Search(ctx, q)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, pg.calls, "nobody waits for a fallback")

	es.err = fmt.Errorf("%w: read claims: boom", ErrSearchDatabase)
	r, err := f.Search(context.Background(), q)
	require.NoError(t, err)
	require.EqualValues(t, 3, r.Total, "pg_trgm still tried")

	es.err, es.res = nil, SearchResult{Total: 9}
	r, err = f.Search(context.Background(), q)
	require.NoError(t, err)
	require.EqualValues(t, 9, r.Total, "breaker still closed")
	require.Equal(t, 3, es.calls)
}

// TestNfrEs_PermanentErrors: which ES answers can never succeed on a retry.
func TestNfrEs_PermanentErrors(t *testing.T) {
	for status, want := range map[int]bool{400: true, 401: true, 403: true, 413: true, 404: false, 408: false,
		409: false, 429: false, 500: false, 503: false} {
		require.Equal(t, want, ESPermanent(fmt.Errorf("wrapped: %w", &ESError{Status: status})), status)
	}
	require.False(t, ESPermanent(errors.New("dial tcp: connection refused")))
	require.False(t, ESPermanent(nil))
	var b bulkResponse
	require.NoError(t, json.Unmarshal([]byte(`{"errors":true,"items":[
		{"index":{"_id":"c","status":400,"error":{"type":"strict_dynamic_mapping_exception","reason":"x"}}}]}`), &b))
	_, err := b.result()
	require.True(t, ESPermanent(err), "a refused bulk item is permanent")
}

// TestNfrEs_QueryBody: paging, only normal claims, the domain filter, the matching rule, no _source.
func TestNfrEs_QueryBody(t *testing.T) {
	d := "health"
	raw, err := json.Marshal(esQuery(SearchQuery{Q: "疫苗 不孕", Domain: &d, Page: 3, PageSize: 20}))
	require.NoError(t, err)
	var b struct {
		From           int  `json:"from"`
		Size           int  `json:"size"`
		TrackTotalHits bool `json:"track_total_hits"`
		Source         bool `json:"_source"`
		Query          struct {
			Bool struct {
				Must []struct {
					Match struct {
						Title struct {
							Query string `json:"query"`
							MSM   string `json:"minimum_should_match"`
						} `json:"title"`
					} `json:"match"`
				} `json:"must"`
				Filter []map[string]map[string]string `json:"filter"`
			} `json:"bool"`
		} `json:"query"`
	}
	require.NoError(t, json.Unmarshal(raw, &b))
	require.Equal(t, 40, b.From)
	require.Equal(t, 20, b.Size)
	require.True(t, b.TrackTotalHits, "total is exact, not capped at 10 000")
	require.False(t, b.Source, "ids only; rows come from PostgreSQL")
	require.Equal(t, "疫苗 不孕", b.Query.Bool.Must[0].Match.Title.Query)
	require.Equal(t, "2<75%", b.Query.Bool.Must[0].Match.Title.MSM)
	require.Equal(t, []map[string]map[string]string{{"term": {"status": "normal"}}, {"term": {"domain": "health"}}},
		b.Query.Bool.Filter)

	raw, err = json.Marshal(esQuery(SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &b))
	require.Len(t, b.Query.Bool.Filter, 1, "no domain: status filter only")
}

// TestNfrEs_BulkStaleIsNotAnError: an older version refused by ES is counted, not returned; another item error is.
func TestNfrEs_BulkStaleIsNotAnError(t *testing.T) {
	var b bulkResponse
	require.NoError(t, json.Unmarshal([]byte(`{"errors":true,"items":[
		{"index":{"_id":"a","status":201}},
		{"index":{"_id":"b","status":409,"error":{"type":"version_conflict_engine_exception","reason":"x"}}}]}`), &b))
	r, err := b.result()
	require.NoError(t, err)
	require.Equal(t, BulkResult{Written: 1, Stale: 1}, r)

	require.NoError(t, json.Unmarshal([]byte(`{"errors":true,"items":[
		{"index":{"_id":"c","status":400,"error":{"type":"strict_dynamic_mapping_exception","reason":"x"}}}]}`), &b))
	_, err = b.result()
	require.Error(t, err)
	require.Equal(t, "strict_dynamic_mapping_exception", esErrType(err))
}

// fakeES answers every request with status (and the product header the official client checks).
func fakeES(t *testing.T, status int, body string) (*ESClient, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := NewESClient(srv.URL)
	require.NoError(t, err)
	return c, &n
}

// TestNfrEs_E36_ESErrorFallsBack: an ES that answers 503, or does not answer, makes the search fall back to PostgreSQL.
func TestNfrEs_E36_ESErrorFallsBack(t *testing.T) {
	es, n := fakeES(t, http.StatusServiceUnavailable, `{"error":{"type":"cluster_block_exception","reason":"x"},"status":503}`)
	pg := &fakeSearcher{res: SearchResult{Total: 2}}
	f := FallbackSearcher{Primary: ESSearcher{ES: es, Alias: "yt_claims"}, Fallback: pg}
	r, err := f.Search(context.Background(), SearchQuery{Q: "疫苗 不孕", Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.EqualValues(t, 2, r.Total)
	require.EqualValues(t, 1, n.Load(), "no retry inside the client")

	down, err := NewESClient("http://127.0.0.1:1") // nothing listens on port 1
	require.NoError(t, err)
	f.Primary = ESSearcher{ES: down, Alias: "yt_claims"}
	r, err = f.Search(context.Background(), SearchQuery{Q: "疫苗 不孕", Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.EqualValues(t, 2, r.Total)
}

// TestNfrEs_ESErrorHTTPStatusIsInfrastructure: an ES answer of 502, 503 or 504 is an infrastructure error for a
// consumer (events/README.md rule 3: retried without counting towards the dead letter); any other status counts
// (CI-B-016, from a1's journal of #147). Checked on the error the index write really returns, wrapped as the indexer
// wraps it, and on a per-document bulk failure.
func TestNfrEs_ESErrorHTTPStatusIsInfrastructure(t *testing.T) {
	for status, want := range map[int]bool{502: true, 503: true, 504: true, 500: false, 400: false, 404: false,
		409: false, 429: false} {
		err := fmt.Errorf("es-indexer-claims: %w", &ESError{Status: status})
		_, infra := kafka.Infrastructure(err)
		require.Equal(t, want, infra, status)
	}

	es, _ := fakeES(t, http.StatusServiceUnavailable, `{"error":{"type":"cluster_block_exception","reason":"x"},"status":503}`)
	_, err := ESIndex{ES: es, Alias: "yt_claims"}.Index(context.Background(), []IndexDoc{{ID: "01JDOC0000000000000000000A", Version: 1}})
	require.Error(t, err)
	dep, infra := kafka.Infrastructure(fmt.Errorf("es-indexer-claims: %w", err))
	require.True(t, infra, "a 503 answer of ES is infrastructure: %v", err)
	require.Equal(t, "http (503)", dep)

	es, _ = fakeES(t, http.StatusBadRequest, `{"error":{"type":"mapper_parsing_exception","reason":"x"},"status":400}`)
	_, err = ESIndex{ES: es, Alias: "yt_claims"}.Index(context.Background(), []IndexDoc{{ID: "01JDOC0000000000000000000A", Version: 1}})
	require.Error(t, err)
	_, infra = kafka.Infrastructure(err)
	require.False(t, infra, "a 400 counts (and the indexer makes it permanent)")
}

// TestNfrEs_SearchTimeout: an ES that hangs is cut off by the search timeout.
func TestNfrEs_SearchTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(block); srv.Close() })
	es, err := NewESClient(srv.URL)
	require.NoError(t, err)
	start := time.Now()
	_, err = ESSearcher{ES: es, Alias: "yt_claims", Timeout: 50 * time.Millisecond}.
		Search(context.Background(), SearchQuery{Q: "疫苗", Page: 1, PageSize: 20})
	require.Error(t, err)
	require.Less(t, time.Since(start), 2*time.Second)
}

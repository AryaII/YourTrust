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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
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
// the hits, do not turn ES off for everyone (review finding 2). Since CI-O-016 the database error does not go to
// pg_trgm either: it is returned (pg_trgm would ask the failing database for more).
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
	_, err = f.Search(context.Background(), q)
	require.ErrorIs(t, err, ErrSearchDatabase)
	require.Equal(t, 0, pg.calls, "pg_trgm not tried: the database is what failed")

	es.err, es.res = nil, SearchResult{Total: 9}
	r, err := f.Search(context.Background(), q)
	require.NoError(t, err)
	require.EqualValues(t, 9, r.Total, "breaker still closed")
	require.Equal(t, 3, es.calls)
}

// blockingSearcher holds every search until release is closed or its context ends; entered receives one value per
// search that started.
type blockingSearcher struct {
	release chan struct{}
	entered chan struct{}
	calls   atomic.Int32
}

func (b *blockingSearcher) Search(ctx context.Context, _ SearchQuery) (SearchResult, error) {
	b.calls.Add(1)
	b.entered <- struct{}{}
	select {
	case <-b.release:
		return SearchResult{Total: 1}, nil
	case <-ctx.Done():
		return SearchResult{}, ctx.Err()
	}
}

// requireBusy checks that err is the 503 SERVICE_UNAVAILABLE of a full or timed-out fallback, with Retry-After: 1
// (CI-B-035 (1)); never the 429 of a rate limit.
func requireBusy(t *testing.T, err error) {
	t.Helper()
	var e *yterr.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, http.StatusServiceUnavailable, e.Status)
	require.Equal(t, oapi.SERVICEUNAVAILABLE, e.Code)
	require.Equal(t, "1", e.Headers["Retry-After"])
}

// TestNfrPerf_SearchFallbackGate (CI-O-016): at most cap(Gate) keyword searches are in the fallback at one time; the
// next one gets 503 at once instead of waiting for a connection, and the newest-claims list (no keyword) passes. A
// freed place is used again.
func TestNfrPerf_SearchFallbackGate(t *testing.T) {
	pg := &blockingSearcher{release: make(chan struct{}), entered: make(chan struct{}, 8)}
	f := FallbackSearcher{Primary: &fakeSearcher{err: errors.New("es down")}, Fallback: pg,
		Breaker: &Breaker{Clock: clock.NewFake(time.Now())}, Gate: NewFallbackGate(2), Timeout: time.Minute}
	q := SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}

	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := f.Search(context.Background(), q); done <- err }()
	}
	<-pg.entered
	<-pg.entered

	start := time.Now()
	_, err := f.Search(context.Background(), q)
	requireBusy(t, err)
	require.Less(t, time.Since(start), 100*time.Millisecond, "a full fallback answers at once")
	require.EqualValues(t, 2, pg.calls.Load())

	go func() { _, _ = f.Search(context.Background(), SearchQuery{Page: 1, PageSize: 20}) }()
	select {
	case <-pg.entered: // the newest claims are not the fallback: no gate
	case <-time.After(5 * time.Second):
		t.Fatal("the list without a keyword waited for the gate")
	}

	close(pg.release)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	r, err := f.Search(context.Background(), q)
	require.NoError(t, err, "the places are free again")
	require.EqualValues(t, 1, r.Total)
	<-pg.entered
}

// TestNfrPerf_SearchFallbackTimeout (CI-O-016): a fallback search that runs out of its time, or whose statement
// PostgreSQL cancelled (statement_timeout, 57014), is 503; a caller that went away gets its own context error.
func TestNfrPerf_SearchFallbackTimeout(t *testing.T) {
	pg := &blockingSearcher{release: make(chan struct{}), entered: make(chan struct{}, 8)}
	f := FallbackSearcher{Fallback: pg, Gate: NewFallbackGate(1), Timeout: 50 * time.Millisecond}
	q := SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}

	start := time.Now()
	_, err := f.Search(context.Background(), q)
	requireBusy(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the cause stays for the log")
	require.Less(t, time.Since(start), time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-pg.entered; <-pg.entered; cancel() }() // the second search is the cancelled one
	f.Timeout = time.Minute
	_, err = f.Search(ctx, q)
	require.ErrorIs(t, err, context.Canceled)
	var e *yterr.Error
	require.False(t, errors.As(err, &e), "not 503: nobody waits for the answer")

	f.Fallback = &fakeSearcher{err: fmt.Errorf("search: %w", &pgconn.PgError{Code: "57014"})}
	_, err = f.Search(context.Background(), q)
	requireBusy(t, err)

	f.Fallback = &fakeSearcher{err: errors.New("search: boom")}
	_, err = f.Search(context.Background(), q)
	require.False(t, errors.As(err, &e), "another failure stays a 500")
}

// TestNfrPerf_RowReadTimeoutIsBusy (CI-O-016, review finding 1): a row read that ran out of time waiting for the pool
// answers 503 like a full fallback; another database error stays a 500; neither trips the breaker nor asks pg_trgm.
func TestNfrPerf_RowReadTimeoutIsBusy(t *testing.T) {
	pg := &fakeSearcher{res: SearchResult{Total: 3}}
	es := &fakeSearcher{err: fmt.Errorf("%w: read claims: %w", ErrSearchDatabase, context.DeadlineExceeded)}
	f := FallbackSearcher{Primary: es, Fallback: pg, Breaker: &Breaker{Clock: clock.NewFake(time.Now())}}
	q := SearchQuery{Q: "疫苗", Page: 1, PageSize: 20}
	_, err := f.Search(context.Background(), q)
	requireBusy(t, err)

	es.err = fmt.Errorf("%w: read claims: boom", ErrSearchDatabase)
	_, err = f.Search(context.Background(), q)
	var e *yterr.Error
	require.False(t, errors.As(err, &e), "a real database error stays a 500")
	require.Equal(t, 0, pg.calls)
	require.Equal(t, 2, es.calls, "breaker still closed")
}

// slowDB is a claimdb.DBTX whose Query takes delay (or ends with its context) and then fails with errSlowDBDone.
type slowDB struct {
	claimdb.DBTX
	delay time.Duration
}

var errSlowDBDone = errors.New("slow db: answered")

func (s slowDB) Query(ctx context.Context, _ string, _ ...interface{}) (pgx.Rows, error) {
	select {
	case <-time.After(s.delay):
		return nil, errSlowDBDone
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestNfrPerf_HydrateHasItsOwnTime (CI-O-016): reading the rows of the hits does not use the time of the ES request.
// ES answers after 150 ms of its 250 ms; the row read then takes 200 ms and still reaches the database's answer
// (here an error, which is ErrSearchDatabase). With one shared budget it was cut off at 250 ms.
func TestNfrPerf_HydrateHasItsOwnTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":1},"hits":[{"_id":"01JDOC0000000000000000000A"}]}}`))
	}))
	t.Cleanup(srv.Close)
	es, err := NewESClient(srv.URL)
	require.NoError(t, err)
	s := ESSearcher{ES: es, Alias: "yt_claims", Pool: slowDB{delay: 200 * time.Millisecond}, Timeout: 250 * time.Millisecond,
		HydrateTimeout: time.Second}
	_, err = s.Search(context.Background(), SearchQuery{Q: "疫苗", Page: 1, PageSize: 20})
	require.ErrorIs(t, err, ErrSearchDatabase)
	require.ErrorIs(t, err, errSlowDBDone, "the row read had its own time")

	s.HydrateTimeout = 50 * time.Millisecond
	_, err = s.Search(context.Background(), SearchQuery{Q: "疫苗", Page: 1, PageSize: 20})
	require.ErrorIs(t, err, ErrSearchDatabase, "a row read that runs out of time is the database's failure")
	require.ErrorIs(t, err, context.DeadlineExceeded)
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
// (CI-B-016, from a1's journal of #147). Checked on the error the index write really returns for a whole-request answer,
// wrapped as the indexer wraps it.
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

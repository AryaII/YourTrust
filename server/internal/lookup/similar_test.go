package lookup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// heldClaims is a fakeClaims whose Similar holds until release is closed, and reports each call on entered.
type heldClaims struct {
	fakeClaims
	release chan struct{}
	entered chan string
	calls   atomic.Int32
}

func (h *heldClaims) Similar(ctx context.Context, q SimilarQuery) ([]Candidate, error) {
	h.calls.Add(1)
	h.entered <- q.TitleChunks[0]
	select {
	case <-h.release:
		return h.similar, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestNfrPerf_LookupSimilarGate (S1 rerun 2027-01-01): at most cap(SimilarGate) similar queries run at one time; the
// next lookup of another page answers at once with 503 SERVICE_UNAVAILABLE and Retry-After: 1 instead of waiting for
// a connection. The exact match of a bound URL does not pass the gate and still answers while it is full. A freed
// place is used again.
func TestNfrPerf_LookupSimilarGate(t *testing.T) {
	c := summaryOf("网传某地自来水价格明天起上涨三成", false)
	bound := mustNorm(t, "https://news.example.com/bound/1")
	f := &heldClaims{
		fakeClaims: fakeClaims{bound: map[string][]string{bound.URLHash: {c.Id}}, claims: map[string]oapi.ClaimSummary{c.Id: c},
			similar: []Candidate{{Claim: c, Similarity: 0.6, Basis: BasisTitle}}},
		release: make(chan struct{}), entered: make(chan string, 8),
	}
	s := &Service{Claims: f, SimilarGate: NewSimilarGate(2)}
	in := func(title string) Input { return Input{Title: title} }

	done := make(chan error, 2)
	for _, title := range []string{"网传甲地地铁将在下个月全面停运", "网传乙地高考相关政策今年起全部取消"} {
		go func() { _, err := s.Lookup(context.Background(), defaultCfg, in(title)); done <- err }()
	}
	<-f.entered
	<-f.entered

	start := time.Now()
	_, err := s.Lookup(context.Background(), defaultCfg, in("网传丙地台风统计数据被人为修改过"))
	var e *yterr.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, http.StatusServiceUnavailable, e.Status)
	require.Equal(t, oapi.SERVICEUNAVAILABLE, e.Code)
	require.Equal(t, "1", e.Headers["Retry-After"])
	require.Less(t, time.Since(start), 100*time.Millisecond, "a full gate answers at once")
	require.EqualValues(t, 2, f.calls.Load(), "the refused lookup never asked PostgreSQL")

	res, err := s.Lookup(context.Background(), defaultCfg, Input{URL: &bound, Title: "网传丙地台风统计数据被人为修改过"})
	require.NoError(t, err, "the exact match is not behind the gate")
	require.Equal(t, oapi.LookupResponseResultTypeExact, res.ResultType)

	close(f.release)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	go func() { <-f.entered }()
	res, err = s.Lookup(context.Background(), defaultCfg, in("网传丙地台风统计数据被人为修改过"))
	require.NoError(t, err, "the places are free again")
	require.Equal(t, oapi.LookupResponseResultTypeRelated, res.ResultType)
}

// TestNfrPerf_LookupSimilarGateOverHTTP: the refused lookup's answer on the wire: 503, code SERVICE_UNAVAILABLE,
// Retry-After: 1 (E13, CI-B-035 (1)).
func TestNfrPerf_LookupSimilarGateOverHTTP(t *testing.T) {
	f := &heldClaims{release: make(chan struct{}), entered: make(chan string, 8)}
	// Module wires SimilarGate with MaxSimilarQueries places: fill them, then one more lookup is refused
	e := httpx.NewEngine(logging.NewTo(io.Discard, "api-server", "error"))
	hh := &harness{e: e}
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Gates: authtest.Gates(&authtest.Accounts{}), Claims: f, Config: staticConfig{cfg: defaultCfg}, Timeout: 5 * time.Second,
	})})
	var wg sync.WaitGroup
	for i := range MaxSimilarQueries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hh.post(body(t, map[string]any{"title": "网传第" + string(rune('A'+i)) + "地疫苗被检出含有有害物质"}), "")
		}()
	}
	for range MaxSimilarQueries {
		<-f.entered
	}
	w := hh.post(body(t, map[string]any{"title": "网传另一地外卖价格明天起上涨三成"}), "")
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), `"SERVICE_UNAVAILABLE"`)
	close(f.release)
	wg.Wait()
}

// TestNfrPerf_LookupSimilarOneQueryPerKey: lookups of the same page that miss together run one similar query; the
// others get its answer. A page with other chunks runs its own.
func TestNfrPerf_LookupSimilarOneQueryPerKey(t *testing.T) {
	c := summaryOf("网传某地芯片价格明天起上涨三成", false)
	f := &heldClaims{
		fakeClaims: fakeClaims{claims: map[string]oapi.ClaimSummary{c.Id: c}, similar: []Candidate{{Claim: c, Similarity: 0.6, Basis: BasisTitle}}},
		release:    make(chan struct{}), entered: make(chan string, 16),
	}
	s := &Service{Claims: f, SimilarGate: NewSimilarGate(4)}
	in := Input{Title: "网传某地芯片价格明天起上涨三成"}
	const n = 10
	results := make(chan oapi.LookupResponse, n)
	errs := make(chan error, n)
	go func() {
		for range n {
			go func() {
				r, err := s.Lookup(context.Background(), defaultCfg, in)
				results <- r
				errs <- err
			}()
		}
	}()
	<-f.entered
	time.Sleep(50 * time.Millisecond) // the other nine are waiting for the first one's answer
	close(f.release)
	for range n {
		require.NoError(t, <-errs)
		r := <-results
		require.Len(t, r.Candidates, 1)
		require.Equal(t, c.Id, r.Candidates[0].Claim.Id)
	}
	require.EqualValues(t, 1, f.calls.Load(), "one query for ten lookups of the same page")

	go func() { <-f.entered }()
	_, err := s.Lookup(context.Background(), defaultCfg, Input{Title: "网传另一地芯片被检出含有有害物质"})
	require.NoError(t, err)
	require.EqualValues(t, 2, f.calls.Load())
}

// TestNfrPerf_LookupSimilarWaiterLeaves: a lookup waiting for another's query stops at its own deadline (E13, 503),
// and the query it waited for is not cancelled by that.
func TestNfrPerf_LookupSimilarWaiterLeaves(t *testing.T) {
	f := &heldClaims{release: make(chan struct{}), entered: make(chan string, 4)}
	s := &Service{Claims: f}
	in := Input{Title: "网传某地退休金将在下个月全面停运"}
	leader := make(chan error, 1)
	go func() { _, err := s.Lookup(context.Background(), defaultCfg, in); leader <- err }()
	<-f.entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := s.Lookup(ctx, defaultCfg, in)
	require.True(t, errors.Is(err, context.DeadlineExceeded), "%v", err)
	var e *yterr.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, http.StatusServiceUnavailable, e.Status)
	close(f.release)
	require.NoError(t, <-leader)
}

// TestNfrPerf_LookupSimilarLeaderGoneWaitersAnswer (review of the S1-rerun PR): the lookup whose query the others wait
// for is cancelled by its client (the side panel closed); the query goes on to its deadline, and a waiter gets the
// answer instead of a 503.
func TestNfrPerf_LookupSimilarLeaderGoneWaitersAnswer(t *testing.T) {
	c := summaryOf("网传某地台风将在下个月全面停运", false)
	f := &heldClaims{
		fakeClaims: fakeClaims{claims: map[string]oapi.ClaimSummary{c.Id: c}, similar: []Candidate{{Claim: c, Similarity: 0.6, Basis: BasisTitle}}},
		release:    make(chan struct{}), entered: make(chan string, 4),
	}
	s := &Service{Claims: f}
	in := Input{Title: "网传某地台风将在下个月全面停运"}
	lctx, cancelLeader := context.WithTimeout(context.Background(), 5*time.Second)
	leader := make(chan error, 1)
	go func() { _, err := s.Lookup(lctx, defaultCfg, in); leader <- err }()
	<-f.entered
	type answer struct {
		r   oapi.LookupResponse
		err error
	}
	waiter := make(chan answer, 1)
	go func() {
		r, err := s.Lookup(context.Background(), defaultCfg, in)
		waiter <- answer{r, err}
	}()
	time.Sleep(30 * time.Millisecond) // the waiter has joined
	cancelLeader()
	time.Sleep(30 * time.Millisecond)
	close(f.release)
	a := <-waiter
	require.NoError(t, a.err)
	require.Len(t, a.r.Candidates, 1, "the waiter got the answer although the leader's client left")
	<-leader
	require.EqualValues(t, 1, f.calls.Load())
}

// panickyClaims panics in Similar when told to.
type panickyClaims struct {
	fakeClaims
	entered chan struct{}
	proceed chan struct{}
}

func (p *panickyClaims) Similar(context.Context, SimilarQuery) ([]Candidate, error) {
	p.entered <- struct{}{}
	<-p.proceed
	panic("boom")
}

// TestNfrPerf_LookupSimilarPanicIsNotEmpty (review of the S1-rerun PR): when the query panics, its waiters answer 503,
// never 200 with no candidates (which would invite a duplicate claim); the panic goes on in the leader.
func TestNfrPerf_LookupSimilarPanicIsNotEmpty(t *testing.T) {
	f := &panickyClaims{entered: make(chan struct{}, 1), proceed: make(chan struct{})}
	s := &Service{Claims: f}
	in := Input{Title: "网传某地外卖被检出含有有害物质"}
	leader := make(chan any, 1)
	go func() {
		defer func() { leader <- recover() }()
		_, _ = s.Lookup(context.Background(), defaultCfg, in)
	}()
	<-f.entered
	waiter := make(chan error, 1)
	go func() { _, err := s.Lookup(context.Background(), defaultCfg, in); waiter <- err }()
	time.Sleep(30 * time.Millisecond) // the waiter has joined
	close(f.proceed)
	require.Equal(t, "boom", <-leader, "the panic goes on in the leader")
	err := <-waiter
	var e *yterr.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, http.StatusServiceUnavailable, e.Status)
}

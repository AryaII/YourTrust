package lookup

import (
	"bytes"
	"context"
	"errors"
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

// TestFR_PL_1_SimilarUnavailable_GateFull (S1 rerun 2027-01-01, CI-B-036 (1)): at most cap(SimilarGate) similar
// queries run at one time; the next lookup of another page answers at once with 200, no candidates, result_type none,
// can_create unchanged and similar_unavailable=true, instead of waiting for a connection. A page whose URL has no
// binding gets the same answer with its url_hash. The exact match of a bound URL does not pass the gate and still
// answers while it is full, without the flag. A freed place is used again.
func TestFR_PL_1_SimilarUnavailable_GateFull(t *testing.T) {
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
	res, err := s.Lookup(context.Background(), defaultCfg, in("网传丙地台风统计数据被人为修改过"))
	require.NoError(t, err, "a full gate is not an error any more")
	requireSimilarUnavailable(t, res)
	require.Less(t, time.Since(start), 100*time.Millisecond, "a full gate answers at once")
	require.EqualValues(t, 2, f.calls.Load(), "the refused lookup never asked PostgreSQL")

	unbound := mustNorm(t, "https://news.example.com/unbound/1")
	res, err = s.Lookup(context.Background(), defaultCfg, Input{URL: &unbound, Title: "网传丙地台风统计数据被人为修改过"})
	require.NoError(t, err)
	requireSimilarUnavailable(t, res)
	require.Equal(t, unbound.URLHash, *res.UrlHash, "the url_hash is still sent back")

	res, err = s.Lookup(context.Background(), defaultCfg, Input{URL: &bound, Title: "网传丙地台风统计数据被人为修改过"})
	require.NoError(t, err, "the exact match is not behind the gate")
	require.Equal(t, oapi.LookupResponseResultTypeExact, res.ResultType)
	require.Nil(t, res.SimilarUnavailable, "an exact match never carries the flag")

	close(f.release)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	go func() { <-f.entered }()
	res, err = s.Lookup(context.Background(), defaultCfg, in("网传丙地台风统计数据被人为修改过"))
	require.NoError(t, err, "the places are free again")
	require.Equal(t, oapi.LookupResponseResultTypeRelated, res.ResultType)
	require.Nil(t, res.SimilarUnavailable)
}

// requireSimilarUnavailable checks the answer of CI-B-036 (1) for a page without an exact match.
func requireSimilarUnavailable(t *testing.T, res oapi.LookupResponse) {
	t.Helper()
	require.Equal(t, oapi.LookupResponseResultTypeNone, res.ResultType)
	require.Empty(t, res.Exact)
	require.NotNil(t, res.Candidates)
	require.Empty(t, res.Candidates)
	require.True(t, res.CanCreate, "can_create unchanged")
	require.NotNil(t, res.SimilarUnavailable)
	require.True(t, *res.SimilarUnavailable)
}

// TestFR_PL_1_SimilarUnavailable_GateFullOverHTTP: the refused lookup's answer on the wire: 200 with
// "similar_unavailable":true, no Retry-After, and no log line at level error (CI-B-036 (1), (4)).
func TestFR_PL_1_SimilarUnavailable_GateFullOverHTTP(t *testing.T) {
	f := &heldClaims{release: make(chan struct{}), entered: make(chan string, 8)}
	// Module wires SimilarGate with MaxSimilarQueries places: fill them, then one more lookup is refused
	logs := &bytes.Buffer{}
	log := logging.NewTo(logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	hh := &harness{e: e}
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Gates: authtest.Gates(&authtest.Accounts{}), Log: log, Claims: f, Config: staticConfig{cfg: defaultCfg}, Timeout: 5 * time.Second,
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
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), `"similar_unavailable":true`)
	requireSimilarUnavailable(t, decode(t, w))
	close(f.release)
	wg.Wait()
	require.NotContains(t, logs.String(), `"level":"error"`)
	require.NotContains(t, logs.String(), "timed out", "a full gate is expected: no log line of its own")
}

// TestFR_PL_1_SimilarUnavailable_Timeout (CI-B-036 (1)): a similarity query that does not finish within the lookup's
// deadline answers 200 with similar_unavailable=true at about the deadline, also for a bound URL whose claims are all
// folded (E26: a miss); over HTTP too, logged at WARN, never at ERROR.
func TestFR_PL_1_SimilarUnavailable_Timeout(t *testing.T) {
	folded := summaryOf("网传某地退休金将在下个月全面停运", true)
	u := mustNorm(t, "https://news.example.com/folded/1")
	f := &fakeClaims{blockSimilar: true, bound: map[string][]string{u.URLHash: {folded.Id}},
		claims: map[string]oapi.ClaimSummary{folded.Id: folded}}
	s := &Service{Claims: f, SimilarGate: NewSimilarGate(MaxSimilarQueries)}
	for _, in := range []Input{{Title: "网传某地退休金将在下个月全面停运"}, {URL: &u, Title: "网传某地退休金将在下个月全面停运"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		start := time.Now()
		res, err := s.Lookup(ctx, defaultCfg, in)
		cancel()
		require.NoError(t, err)
		requireSimilarUnavailable(t, res)
		require.Less(t, time.Since(start), time.Second)
	}
	require.Len(t, s.SimilarGate, 0, "the timed-out queries gave their places back")

	h := newHarness(t, &fakeClaims{blockSimilar: true}, defaultCfg, nil) // lookup timeout 300 ms
	start := time.Now()
	w := h.post(body(t, map[string]any{"url": "https://example.com/a", "title": "标题"}), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	requireSimilarUnavailable(t, decode(t, w))
	require.Less(t, time.Since(start), 2*time.Second)
	require.Contains(t, h.logs.String(), "lookup similar step timed out")
	require.Contains(t, h.logs.String(), `"level":"warn"`)
	require.NotContains(t, h.logs.String(), `"level":"error"`)
}

// TestFR_PL_1_SimilarUnavailable_OtherErrorsStay503 (CI-B-036 (1) keeps E13): a similar step that fails for another
// reason than the gate or the time (a database error), and a lookup that cannot read the bound claims at all, still
// answer 503 SERVICE_UNAVAILABLE.
func TestFR_PL_1_SimilarUnavailable_OtherErrorsStay503(t *testing.T) {
	in := Input{Title: "网传某地退休金将在下个月全面停运"}
	var e *yterr.Error
	_, err := (&Service{Claims: &fakeClaims{err: errors.New("connection refused")}}).Lookup(context.Background(), defaultCfg, in)
	require.ErrorAs(t, err, &e)
	require.Equal(t, http.StatusServiceUnavailable, e.Status)

	// a database error that arrives after the deadline is still a database error, not a timeout
	late := &lateError{}
	lctx, lcancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer lcancel()
	_, err = (&Service{Claims: late}).Lookup(lctx, defaultCfg, in)
	require.ErrorAs(t, err, &e, "an error after the deadline is not a timeout")
	require.Equal(t, http.StatusServiceUnavailable, e.Status)

	u := mustNorm(t, "https://news.example.com/hang/1")
	tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer tcancel()
	_, err = (&Service{Claims: &fakeClaims{block: true}}).Lookup(tctx, defaultCfg, Input{URL: &u, Title: in.Title})
	require.ErrorAs(t, err, &e, "the bound claims could not be read at all")
	require.Equal(t, http.StatusServiceUnavailable, e.Status)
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

// TestNfrPerf_LookupSimilarWaiterLeaves: a lookup waiting for another's query stops at its own deadline and answers
// 200 with similar_unavailable=true (CI-B-036 (1): its similar step ran out of time), and the query it waited for is
// not cancelled by that.
func TestNfrPerf_LookupSimilarWaiterLeaves(t *testing.T) {
	f := &heldClaims{release: make(chan struct{}), entered: make(chan string, 4)}
	s := &Service{Claims: f}
	in := Input{Title: "网传某地退休金将在下个月全面停运"}
	leader := make(chan error, 1)
	go func() { _, err := s.Lookup(context.Background(), defaultCfg, in); leader <- err }()
	<-f.entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	res, err := s.Lookup(ctx, defaultCfg, in)
	require.NoError(t, err)
	requireSimilarUnavailable(t, res)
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

// lateError's Similar waits past the deadline, then fails with an error that is not a timeout.
type lateError struct{ fakeClaims }

func (l *lateError) Similar(ctx context.Context, _ SimilarQuery) ([]Candidate, error) {
	<-ctx.Done()
	return nil, errors.New("connection reset by peer")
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

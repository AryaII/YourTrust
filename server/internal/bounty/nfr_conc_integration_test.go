//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// NFR-CONC (PRD 9 并发): concurrent state transitions on one bounty have exactly one winner. The suite goes beyond
// the per-feature races (E49, E53, E55, FR-BT-7): many contenders per round, users and timeout scans mixed, identical
// retries under one Idempotency-Key, and whole lifecycles that cross accounts on a small pool.

// Outcome labels of a contender: "200", "<status> <code>" for an HTTP refusal, "scan" for a timeout scan that ran
// without error. Safe to call from any goroutine (no require).
func outcomeOf(w *httptest.ResponseRecorder) string {
	if w.Code == http.StatusOK {
		return "200"
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		return fmt.Sprintf("%d <unreadable body %q>", w.Code, w.Body.String())
	}
	return fmt.Sprintf("%d %s", w.Code, body.Code)
}

const (
	o200     = "200"
	oScan    = "scan"
	oIllegal = "409 " + string(oapi.ILLEGALSTATETRANSITION)
	oTaken   = "409 " + string(oapi.BOUNTYALREADYTAKEN)
)

// contest starts all contenders at the same instant and counts their outcomes.
func contest(cs []func() string) map[string]int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	out := map[string]int{}
	start := make(chan struct{})
	for _, c := range cs {
		wg.Add(1)
		go func(c func() string) {
			defer wg.Done()
			<-start
			o := c()
			mu.Lock()
			out[o]++
			mu.Unlock()
		}(c)
	}
	close(start)
	wg.Wait()
	return out
}

func repeat(n int, c func() string) []func() string {
	cs := make([]func() string, n)
	for i := range cs {
		cs[i] = c
	}
	return cs
}

// scanner wraps a timeout scan as a contender, as cmd/worker runs it (own service, harness clock).
func (h *harness) scanner(run scanFunc) func() string {
	return func() string {
		if _, err := run(context.Background(), h.workerSvc(), h.pool); err != nil {
			return "scan error: " + err.Error()
		}
		return oScan
	}
}

type scanFunc func(ctx context.Context, s *Service, pool *pgxpool.Pool) (int, error)

func expireScan(ctx context.Context, s *Service, pool *pgxpool.Pool) (int, error) {
	return s.ExpireDeadlines(ctx, pool, 50)
}

func autoAcceptScan(ctx context.Context, s *Service, pool *pgxpool.Pool) (int, error) {
	return s.AutoAccept(ctx, pool, 50)
}

func autoResultScan(ctx context.Context, s *Service, pool *pgxpool.Pool) (int, error) {
	return s.AutoAcceptResult(ctx, pool, 50)
}

// concOutcome is what one winning reason must leave behind.
type concOutcome struct {
	to       Status
	codes    map[string]int // every contender's outcome
	postings []string       // posting key suffixes written exactly once; the others not at all
}

// concCase: setup brings a fresh bounty to from (the clock set as the case needs) and returns its contenders.
type concCase struct {
	name  string
	from  Status
	setup func(h *harness) (id string, cs []func() string)
	wins  map[string]concOutcome // keyed by the reason of the one transition
}

var bountyPostingSuffixes = []string{"refund", "hold_release", "settle"}

// TestNfrConc_ContestedStates_Integration: every state with more than one trigger reachable in M1, raced by many
// contenders at once (users with distinct keys, plus the timeout scan where the clock makes it legal), 10 rounds
// each. Every round: exactly one bounty_events row and one bounty.status_changed row leave the start state, version
// +1, the winner's postings exactly once and no other, every loser 409 with the code the contract names, nothing
// else written. The clock runs 60 days back so the scans only reach bounties of such a clock.
func TestNfrConc_ContestedStates_Integration(t *testing.T) {
	h := newPastHarness(t)
	const rounds = 10

	cases := []concCase{
		{
			name: "open: 10 takes vs 10 cancels", from: StatusOpen,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				poster, id := h.openBounty(10)
				var cs []func() string
				for i := 0; i < 10; i++ {
					taker := h.user()
					cs = append(cs, func() string { return outcomeOf(h.take(taker, newKey(), id)) })
				}
				cs = append(cs, repeat(10, func() string { return outcomeOf(h.cancel(poster, newKey(), id)) })...)
				return id, cs
			},
			wins: map[string]concOutcome{
				"taken":     {StatusInProgress, map[string]int{o200: 1, oTaken: 9, oIllegal: 10}, nil},
				"cancelled": {StatusCancelled, map[string]int{o200: 1, oIllegal: 19}, []string{"refund", "hold_release"}},
			},
		},
		{
			name: "open at its deadline: 10 cancels vs 3 expiry scans (B4 vs B3, CI-045)", from: StatusOpen,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				poster, id := h.openBounty(10)
				h.clk.Set(h.deadlineOf(id))
				cs := repeat(10, func() string { return outcomeOf(h.cancel(poster, newKey(), id)) })
				return id, append(cs, repeat(3, h.scanner(expireScan))...)
			},
			wins: map[string]concOutcome{
				"cancelled": {StatusCancelled, map[string]int{o200: 1, oIllegal: 9, oScan: 3}, []string{"refund", "hold_release"}},
				"no_taker":  {StatusRefunded, map[string]int{oIllegal: 10, oScan: 3}, []string{"refund", "hold_release"}},
			},
		},
		{
			name: "in_progress: 10 submits by the taker", from: StatusInProgress,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				_, taker, id := h.inProgress(10)
				return id, repeat(10, func() string { return outcomeOf(h.submit(taker, newKey(), id, validSubmission())) })
			},
			wins: map[string]concOutcome{
				"submitted": {StatusAIPrecheck, map[string]int{o200: 1, oIllegal: 9}, nil},
			},
		},
		{
			name: "in_progress at its deadline: 5 submits vs 3 expiry scans (B5 vs B6, E53)", from: StatusInProgress,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				_, taker, id := h.inProgress(10)
				h.clk.Set(h.deadlineOf(id))
				cs := repeat(5, func() string { return outcomeOf(h.submit(taker, newKey(), id, validSubmission())) })
				return id, append(cs, repeat(3, h.scanner(expireScan))...)
			},
			wins: map[string]concOutcome{
				"submitted":       {StatusAIPrecheck, map[string]int{o200: 1, oIllegal: 4, oScan: 3}, nil},
				"deadline_missed": {StatusRefunded, map[string]int{oIllegal: 5, oScan: 3}, []string{"refund", "hold_release"}},
			},
		},
		{
			name: "pending_acceptance before due_at: 5 accepts vs 5 rejects (B10 vs B11)", from: StatusPendingAcceptance,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				poster, _, id := h.awaitingAcceptance(10)
				h.clk.Set(h.dueOf(id).Add(-time.Second))
				cs := repeat(5, func() string { return outcomeOf(h.accept(poster, newKey(), id)) })
				return id, append(cs, repeat(5, func() string { return outcomeOf(h.reject(poster, newKey(), id, rejectBody())) })...)
			},
			wins: map[string]concOutcome{
				"accepted": {StatusCompleted, map[string]int{o200: 1, oIllegal: 9}, []string{"settle", "hold_release"}},
				"rejected": {StatusRejected, map[string]int{o200: 1, oIllegal: 9}, nil},
			},
		},
		{
			name: "pending_acceptance at due_at: 5 accepts vs 3 auto-accept scans (E55)", from: StatusPendingAcceptance,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				poster, _, id := h.awaitingAcceptance(10)
				h.clk.Set(*h.dueOf(id))
				cs := repeat(5, func() string { return outcomeOf(h.accept(poster, newKey(), id)) })
				return id, append(cs, repeat(3, h.scanner(autoAcceptScan))...)
			},
			wins: map[string]concOutcome{
				"accepted":      {StatusCompleted, map[string]int{o200: 1, oIllegal: 4, oScan: 3}, []string{"settle", "hold_release"}},
				"auto_accepted": {StatusCompleted, map[string]int{oIllegal: 5, oScan: 3}, []string{"settle", "hold_release"}},
			},
		},
		{
			name: "rejected at due_at: 5 accept-results vs 3 no-reply scans (B12)", from: StatusRejected,
			setup: func(h *harness) (string, []func() string) {
				h.clk.Set(pastBase())
				_, taker, id := h.rejectedBounty(10)
				h.clk.Set(*h.dueOf(id))
				cs := repeat(5, func() string { return outcomeOf(h.acceptResult(taker, newKey(), id)) })
				return id, append(cs, repeat(3, h.scanner(autoResultScan))...)
			},
			wins: map[string]concOutcome{
				"result_accepted":      {StatusRefunded, map[string]int{o200: 1, oIllegal: 4, oScan: 3}, []string{"refund", "hold_release"}},
				"auto_result_accepted": {StatusRefunded, map[string]int{oIllegal: 5, oScan: 3}, []string{"refund", "hold_release"}},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			outer := h.t
			h.t = t
			defer func() { h.t = outer }()
			wins := map[string]int{}
			for round := 0; round < rounds; round++ {
				id, cs := c.setup(h)
				before := h.versionOf(id)
				for _, s := range bountyPostingSuffixes {
					require.Zero(t, h.txnCount("bounty:"+id+":"+s), "round %d: %s before the race", round, s)
				}

				got := contest(cs)

				var reason, to string
				require.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status=$2`,
					id, string(c.from)), "round %d: exactly one transition leaves %s (outcomes %v)", round, c.from, got)
				require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT reason, to_status FROM bounty_events
					WHERE bounty_id=$1 AND from_status=$2`, id, string(c.from)).Scan(&reason, &to))
				want, ok := c.wins[reason]
				require.True(t, ok, "round %d: unexpected winner %q (outcomes %v)", round, reason, got)
				wins[reason]++

				assert.Equal(t, want.codes, got, "round %d, winner %s", round, reason)
				assert.Equal(t, string(want.to), to)
				assert.Equal(t, string(want.to), h.count2status(id), "round %d: no second transition after the winner", round)
				assert.Equal(t, before+1, h.versionOf(id), "round %d: version +1 exactly once", round)
				assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2
					AND payload->'payload'->>'from_status'=$3`, EventStatusChanged, id, string(c.from)), "round %d: one outbox row", round)
				for _, s := range bountyPostingSuffixes {
					n := int64(0)
					for _, p := range want.postings {
						if p == s {
							n = 1
						}
					}
					assert.Equal(t, n, h.txnCount("bounty:"+id+":"+s), "round %d: posting %s", round, s)
				}
			}
			t.Logf("%s: winners over %d rounds: %v", c.name, rounds, wins)
			requireLedgerInvariants(t, h.pool)
		})
	}
}

func (h *harness) versionOf(id string) int64 {
	return h.count(`SELECT version FROM bounties WHERE id=$1`, id)
}

// TestNfrConc_100Takes_Integration is the PRD 9 acceptance check: 100 different users take one bounty at the same
// moment through the API, on a pool of 10 connections, with and without Redis. Exactly one 200 and 99 × 409
// BOUNTY_ALREADY_TAKEN; the winner is taker_id; one event row, one outbox row, version 2, no money moved.
func TestNfrConc_100Takes_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		t.Run(fmt.Sprintf("redis=%v", withRedis), func(t *testing.T) {
			h := buildHarnessPool(t, withRedis, 10)
			poster, id := h.openBounty(10)
			takers := make([]string, 100)
			for i := range takers {
				takers[i] = h.user()
			}
			before := h.snap(id, poster)

			var mu sync.Mutex
			winners := []string{}
			cs := make([]func() string, len(takers))
			for i, u := range takers {
				cs[i] = func() string {
					o := outcomeOf(h.take(u, newKey(), id))
					if o == o200 {
						mu.Lock()
						winners = append(winners, u)
						mu.Unlock()
					}
					return o
				}
			}
			start := time.Now()
			got := contest(cs)
			elapsed := time.Since(start)
			t.Logf("100 concurrent takes on a 10-connection pool (redis=%v): %v in %s", withRedis, got,
				elapsed.Round(time.Millisecond))

			require.Equal(t, map[string]int{o200: 1, oTaken: 99}, got)
			require.Len(t, winners, 1)
			require.NotNil(t, h.takerOf(id))
			assert.Equal(t, winners[0], *h.takerOf(id))
			after := h.snap(id, poster)
			assert.Equal(t, "in_progress", after.status)
			assert.Equal(t, int32(2), after.version)
			assert.Equal(t, before.events+1, after.events)
			assert.Equal(t, before.outbox+1, after.outbox)
			assert.Equal(t, []int64{before.txns, before.available, before.frozen}, []int64{after.txns, after.available, after.frozen},
				"B2 moves no money")
			for _, u := range takers {
				if u != winners[0] {
					assert.Zero(t, h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1`, u))
				}
			}
			requireLedgerInvariants(t, h.pool)
		})
	}
}

// TestNfrConc_SameKeyBurst_Integration: a client retries one intent 20 times at once (same user, same
// Idempotency-Key, same body). The transition happens once and its postings once. Every 200 carries the same body
// and only one of them is not a replay. With Redis the copies that arrive while the first runs get 409
// REQUEST_IN_PROGRESS; without Redis the PostgreSQL key row makes them wait and replay, so all 20 are 200.
func TestNfrConc_SameKeyBurst_Integration(t *testing.T) {
	type op struct {
		name     string
		prepare  func(h *harness) (user, id string, call func(user, key, id string) *httptest.ResponseRecorder)
		to       Status
		postings []string
	}
	ops := []op{
		{"take", func(h *harness) (string, string, func(string, string, string) *httptest.ResponseRecorder) {
			_, id := h.openBounty(10)
			return h.user(), id, h.take
		}, StatusInProgress, nil},
		{"cancel", func(h *harness) (string, string, func(string, string, string) *httptest.ResponseRecorder) {
			poster, id := h.openBounty(10)
			return poster, id, h.cancel
		}, StatusCancelled, []string{"refund", "hold_release"}},
		{"accept", func(h *harness) (string, string, func(string, string, string) *httptest.ResponseRecorder) {
			poster, _, id := h.awaitingAcceptance(10)
			return poster, id, h.accept
		}, StatusCompleted, []string{"settle", "hold_release"}},
	}
	for _, withRedis := range []bool{true, false} {
		for _, o := range ops {
			t.Run(fmt.Sprintf("%s redis=%v", o.name, withRedis), func(t *testing.T) {
				h := buildHarness(t, withRedis)
				user, id, call := o.prepare(h)
				key := newKey()
				var mu sync.Mutex
				var bodies []string
				fresh := 0
				got := contest(repeat(20, func() string {
					w := call(user, key, id)
					if w.Code == http.StatusOK {
						mu.Lock()
						bodies = append(bodies, w.Body.String())
						if w.Header().Get(idempotency.HeaderReplayed) != "true" {
							fresh++
						}
						mu.Unlock()
					}
					return outcomeOf(w)
				}))
				t.Logf("20 identical %s requests (redis=%v): %v", o.name, withRedis, got)

				if withRedis {
					assert.Subset(t, []string{o200, "409 " + string(oapi.REQUESTINPROGRESS)}, keys(got))
				} else {
					assert.Equal(t, map[string]int{o200: 20}, got)
				}
				require.NotEmpty(t, bodies)
				for _, b := range bodies[1:] {
					assert.JSONEq(t, bodies[0], b, "every 200 is the first response")
				}
				assert.Equal(t, 1, fresh, "exactly one response is not a replay")
				assert.Equal(t, string(o.to), h.count2status(id))
				assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND to_status=$2`,
					id, string(o.to)))
				for _, s := range o.postings {
					assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":"+s), s)
				}
				// after the burst, the same key replays forever
				w := call(user, key, id)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.JSONEq(t, bodies[0], w.Body.String())
				requireLedgerInvariants(t, h.pool)
			})
		}
	}
}

func keys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestNfrConc_RingLifecycles_Integration: 16 users in a ring, user i posts bounty i and takes bounty i−1, all 16
// lifecycles (publish, take, submit, B9, accept) run at the same time on a pool of 4 connections. Every transaction
// that settles locks a poster's and a taker's accounts, and each user is the poster of one bounty and the taker of
// another, so a lock order that depended on the role would deadlock (40P01). All 16 complete within the deadline,
// and every user ends at funding − fee (paid the reward as poster, received one as taker, hold back), frozen 0.
func TestNfrConc_RingLifecycles_Integration(t *testing.T) {
	const n, reward, funding = 16, int64(10), int64(100)
	h := buildHarnessPool(t, true, 4)
	users := make([]string, n)
	claims := make([]string, n)
	for i := range users {
		users[i] = h.user()
		h.fund(users[i], funding)
		h.setRep(users[i], "health", 100)
		claims[i] = h.newClaim(false)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	errs := make([]string, n)
	bountyIDs := make([]string, n)
	var published sync.WaitGroup // every bounty is open before any take, so all takes run against all publishes' tails
	published.Add(n)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			poster := users[i]
			step := func(name string, w *httptest.ResponseRecorder, want int) bool {
				if w.Code != want {
					errs[i] = fmt.Sprintf("%s: %d %s", name, w.Code, w.Body.String())
					return false
				}
				return true
			}
			w := h.call(ctx, http.MethodPost, "/api/v1/bounties", poster, newKey(), h.req(claims[i], reward))
			ok := step("publish", w, http.StatusCreated)
			if ok {
				var d oapi.BountyDetail
				if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
					errs[i], ok = "publish body: "+err.Error(), false
				}
				bountyIDs[i] = d.Bounty.Id
			}
			published.Done()
			published.Wait()
			if !ok {
				return
			}
			id, taker := bountyIDs[i], users[(i+1)%n]
			if !step("take", h.call(ctx, http.MethodPost, takePath(id), taker, newKey(), nil), http.StatusOK) ||
				!step("submit", h.call(ctx, http.MethodPost, submitPath(id), taker, newKey(), validSubmission()), http.StatusOK) {
				return
			}
			if err := h.applyIn(h.svc, id, TrigPrecheckPassed, nil); err != nil {
				errs[i] = "B9: " + err.Error()
				return
			}
			step("accept", h.call(ctx, http.MethodPost, acceptPath(id), poster, newKey(), nil), http.StatusOK)
		}(i)
	}
	wg.Wait()
	t.Logf("%d ring lifecycles (5 transactions each) on a 4-connection pool took %s", n, time.Since(start).Round(time.Millisecond))

	for i := range errs {
		require.Empty(t, errs[i], "lifecycle %d", i)
	}
	hold := reward * 20 / 100
	for i, u := range users {
		assert.Equal(t, "completed", h.count2status(bountyIDs[i]))
		assert.Equal(t, funding-1, h.balance(u, ledger.KindAvailable), "user %d: funding − fee", i)
		assert.Zero(t, h.balance(u, ledger.KindFrozen), "user %d: nothing left frozen (reward %d + hold %d)", i, reward, hold)
	}
	requireLedgerInvariants(t, h.pool)
}

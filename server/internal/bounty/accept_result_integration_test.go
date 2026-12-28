//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

func acceptResultPath(id string) string { return "/api/v1/bounties/" + id + "/accept-result" }

func (h *harness) acceptResult(user, key, id string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, acceptResultPath(id), user, key, nil)
}

// rejectedBounty brings a mode=human bounty of reward to rejected the way production does (publish, take, submit,
// B9, then the poster's reject through the API). due_at = clock + 48 h (bounty.taker_response_hours).
func (h *harness) rejectedBounty(reward int64) (poster, taker, id string) {
	h.t.Helper()
	poster, taker, id = h.awaitingAcceptance(reward)
	w := h.reject(poster, newKey(), id, rejectBody())
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return poster, taker, id
}

func (h *harness) autoAcceptResult() int {
	h.t.Helper()
	n, err := h.workerSvc().AutoAcceptResult(context.Background(), h.pool, 50)
	require.NoError(h.t, err)
	return n
}

// requireResultRefundedBy checks the end of B12 for a mode=human bounty of reward published by a poster funded with
// 3×reward+10: refunded, hold released, version+1, due_at cleared, reject_reason kept, exactly one event with reason
// and actor, one bounty.status_changed outbox row, P-REFUND and P-RELEASE once each and no P-SETTLE, the fee kept,
// the poster back at funding − fee, nothing to the taker, and the taker's E51 slot freed.
func (h *harness) requireResultRefundedBy(id, poster, taker, reason string, actor Actor, actorID *string, reward int64, before accSnap) {
	h.t.Helper()
	t := h.t
	after := h.accSnap(id, poster, taker)
	assert.Equal(t, []string{"refunded", "released"}, []string{after.status, after.holdState})
	assert.Equal(t, before.version+1, after.version)
	assert.Nil(t, after.dueAt, "due_at cleared")
	assert.Equal(t, before.rejectReason, after.rejectReason, "the poster's reason stays on record")
	assert.Nil(t, after.resultPublicAt)

	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND to_status='refunded'`, id))
	var actorType string
	var gotActor *string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT actor_type, actor_id FROM bounty_events
		WHERE bounty_id=$1 AND to_status='refunded' AND from_status='rejected' AND reason=$2`, id, reason).Scan(&actorType, &gotActor))
	assert.Equal(t, string(actor), actorType)
	assert.Equal(t, actorID, gotActor)

	var payload json.RawMessage
	var producer string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload', payload->>'producer' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'to_status'='refunded'`, id, EventStatusChanged).Scan(&payload, &producer))
	assert.JSONEq(t, `{"bounty_id":"`+id+`","from_status":"rejected","to_status":"refunded","reason":"`+reason+`","actor_type":"`+string(actor)+`","taker_id":"`+taker+`"}`, string(payload))
	assert.Equal(t, outbox.ProducerServer, producer)

	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
	assert.Zero(t, h.txnCount("bounty:"+id+":settle"))
	assert.Equal(t, int64(1), h.incomeOf(id), "the 1-point fee is never refunded")
	assert.Equal(t, 3*reward+10-1, h.balance(poster, ledger.KindAvailable), "reward and hold back, fee gone")
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Zero(t, h.balance(taker, ledger.KindAvailable), "the taker gets nothing")
	assert.Zero(t, h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status IN
		('in_progress','ai_precheck','pending_acceptance','rejected','arbitrating')`, taker), "E51 slot freed")
}

// B12 by the taker: 200 refunded, P-REFUND (100 back) + P-RELEASE (hold 20 back), fee kept, nothing to the taker.
func TestFR_BT_7_AcceptResult_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.rejectedBounty(100)
	assert.Equal(t, int64(100+20), h.balance(poster, ledger.KindFrozen), "reward and hold frozen while rejected")
	h.clk.Advance(3 * time.Hour)
	before := h.accSnap(id, poster, taker)

	w := h.acceptResult(taker, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r := decode[oapi.BountyStatusResult](t, w)
	assert.Equal(t, id, r.BountyId)
	assert.Equal(t, oapi.BountyStatusResultStatus("refunded"), r.Status)
	assert.Equal(t, int(before.version)+1, r.Version)

	h.requireResultRefundedBy(id, poster, taker, "result_accepted", ActorUser, &taker, 100, before)
	requireLedgerInvariants(t, h.pool)
}

// mode=ai: the AI taker accepts the rejection; P-REFUND only (nothing was held), hold_state stays none.
func TestFR_BT_7_AcceptResultAI_NoHold_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 100)
	id := h.publishedAI(poster, 50)
	ai := h.aiUser()
	require.Equal(t, http.StatusOK, h.take(ai, newKey(), id).Code)
	require.Equal(t, http.StatusOK, h.submit(ai, newKey(), id, validSubmission()).Code)
	require.NoError(t, h.applyIn(h.svc, id, TrigPrecheckPassed, nil))
	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)

	w := h.acceptResult(ai, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	s := h.snap(id, poster)
	assert.Equal(t, []string{"refunded", "none"}, []string{s.status, s.holdState})
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Zero(t, h.txnCount("bounty:"+id+":hold_release"))
	assert.Zero(t, h.txnCount("bounty:"+id+":settle"))
	assert.Equal(t, int64(99), s.available, "reward back, fee kept")
	assert.Zero(t, s.frozen)
	assert.Zero(t, h.balance(ai, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// Only the taker may accept the result (FR-BT-10 for this endpoint): the poster and a stranger get 403 FORBIDDEN; no
// token 401, unknown or malformed id 404, no Idempotency-Key 400. Nothing is written.
func TestFR_BT_7_Access_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.rejectedBounty(10)
	stranger := h.user()
	before := h.accSnap(id, poster, taker)
	h.requireAccRefused(h.acceptResult(poster, newKey(), id), http.StatusForbidden, oapi.FORBIDDEN, id, poster, taker, before)
	h.requireAccRefused(h.acceptResult(stranger, newKey(), id), http.StatusForbidden, oapi.FORBIDDEN, id, poster, taker, before)
	h.requireAccRefused(h.acceptResult(taker, newKey(), ids.NewULID()), http.StatusNotFound, oapi.NOTFOUND, id, poster, taker, before)
	h.requireAccRefused(h.acceptResult(taker, newKey(), "not-a-ulid"), http.StatusNotFound, oapi.NOTFOUND, id, poster, taker, before)
	w := h.acceptResult("", newKey(), id)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, before, h.accSnap(id, poster, taker))
	h.requireAccRefused(h.acceptResult(taker, "", id), http.StatusBadRequest, oapi.IDEMPOTENCYKEYREQUIRED, id, poster, taker, before)
}

// Accept-result from every status but rejected: the taker gets 409 ILLEGAL_STATE_TRANSITION and nothing is written.
// Live states keep the taker and are set directly (money frozen as published); completed and refunded are reached
// through real transitions. open and cancelled have no taker, so nobody is the taker: 403 FORBIDDEN.
func TestFR_BT_7_IllegalStates_Integration(t *testing.T) {
	h := newHarness(t)
	for _, s := range AllStatuses {
		if s == StatusRejected {
			continue
		}
		t.Run(string(s), func(t *testing.T) {
			poster, taker, id := h.rejectedBounty(10)
			want, code := http.StatusConflict, oapi.ILLEGALSTATETRANSITION
			switch s {
			case StatusCompleted:
				poster, taker, id = h.awaitingAcceptance(10)
				require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
			case StatusRefunded:
				require.Equal(t, http.StatusOK, h.acceptResult(taker, newKey(), id).Code)
			case StatusCancelled:
				poster, id = h.openBounty(10)
				require.Equal(t, http.StatusOK, h.cancel(poster, newKey(), id).Code)
				want, code = http.StatusForbidden, oapi.FORBIDDEN
			case StatusOpen:
				poster, id = h.openBounty(10)
				want, code = http.StatusForbidden, oapi.FORBIDDEN
			default:
				_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2 WHERE id=$1`, id, string(s))
				require.NoError(t, err)
			}
			before := h.accSnap(id, poster, taker)
			require.Equal(t, string(s), before.status)
			h.requireAccRefused(h.acceptResult(taker, newKey(), id), want, code, id, poster, taker, before)
		})
	}
	requireLedgerInvariants(t, h.pool)
}

// Replay with the same Idempotency-Key, with and without Redis: the stored 200 comes back with Idempotent-Replayed,
// and no posting runs a second time. A new key afterwards is 409.
func TestFR_BT_7_Replay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		h := buildHarness(t, withRedis)
		poster, taker, id := h.rejectedBounty(100)
		key := newKey()
		first := h.acceptResult(taker, key, id)
		require.Equal(t, http.StatusOK, first.Code, first.Body.String())
		after := h.accSnap(id, poster, taker)
		for i := 0; i < 3; i++ {
			again := h.acceptResult(taker, key, id)
			require.Equal(t, http.StatusOK, again.Code, again.Body.String())
			assert.JSONEq(t, first.Body.String(), again.Body.String())
			assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
		}
		assert.Equal(t, after, h.accSnap(id, poster, taker), "replay changes nothing (redis=%v)", withRedis)
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
		h.requireAccRefused(h.acceptResult(taker, newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, after)
		requireLedgerInvariants(t, h.pool)
	}
}

// 12 concurrent accept-results with different keys: one 200, eleven 409, one refund.
func TestFR_BT_7_AcceptResultConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.rejectedBounty(100)
	before := h.accSnap(id, poster, taker)
	codes := h.race(12, func(int) *httptest.ResponseRecorder { return h.acceptResult(taker, newKey(), id) })
	assert.Equal(t, map[string]int{"OK": 1, "Conflict ILLEGAL_STATE_TRANSITION": 11}, codes)
	h.requireResultRefundedBy(id, poster, taker, "result_accepted", ActorUser, &taker, 100, before)
	requireLedgerInvariants(t, h.pool)
}

// The 48 h no-reply scan (B12 auto_accept_result): a rejected bounty whose due_at is exactly now is refunded by the
// system (reason auto_result_accepted, no actor id); one due a second later is left alone, and so is a
// pending_acceptance bounty that is due (that is the B10 scan's); a second run is a no-op.
func TestFR_BT_7_AutoAcceptResult_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, id := h.rejectedBounty(100)
	rejectedAt := h.clk.Now()
	h.clk.Advance(time.Second)
	p2, t2, notYet := h.rejectedBounty(100)
	due := *h.dueOf(id)
	require.True(t, rejectedAt.Add(48*time.Hour).Equal(due), "B11 sets due_at = now + 48 h")
	h.clk.Set(due.Add(-48 * time.Hour))
	p3, t3, pending := h.awaitingAcceptance(100) // due at the same moment, but pending_acceptance

	before := h.accSnap(id, poster, taker)
	before3 := h.accSnap(pending, p3, t3)
	h.clk.Set(due)
	assert.GreaterOrEqual(t, h.autoAcceptResult(), 1)
	h.requireResultRefundedBy(id, poster, taker, "auto_result_accepted", ActorSystem, nil, 100, before)
	assert.Equal(t, "rejected", h.count2status(notYet), "due a second later")
	assert.Equal(t, before3, h.accSnap(pending, p3, t3), "pending_acceptance is not this scan's")

	after := h.accSnap(id, poster, taker)
	before2 := h.accSnap(notYet, p2, t2)
	assert.Zero(t, h.autoAcceptResult(), "nothing due any more")
	assert.Equal(t, after, h.accSnap(id, poster, taker))
	assert.Equal(t, before2, h.accSnap(notYet, p2, t2))

	h.clk.Advance(time.Second)
	assert.Equal(t, 1, h.autoAcceptResult())
	h.requireResultRefundedBy(notYet, p2, t2, "auto_result_accepted", ActorSystem, nil, 100, before2)
	requireLedgerInvariants(t, h.pool)
}

// Deterministic halves of the race between the taker and the scan. (1) The scan wins: the taker's accept-result
// afterwards is 409 and writes nothing. (2) The taker's call holds the row: the scan skips it instead of waiting, the
// call commits with reason result_accepted, and the next scan does not match the refunded row.
func TestFR_BT_7_FirstWins_Integration(t *testing.T) {
	h := newPastHarness(t)

	poster, taker, id := h.rejectedBounty(100)
	before := h.accSnap(id, poster, taker)
	h.clk.Set(*h.dueOf(id))
	h.autoAcceptResult()
	after := h.accSnap(id, poster, taker)
	h.requireAccRefused(h.acceptResult(taker, newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, after)
	h.requireResultRefundedBy(id, poster, taker, "auto_result_accepted", ActorSystem, nil, 100, before)

	poster, taker, id = h.rejectedBounty(100)
	before = h.accSnap(id, poster, taker)
	h.clk.Set(*h.dueOf(id))
	ctx := context.Background()
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	b, err := lockForTransition(ctx, tx, id) // the taker's request, in flight
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.autoAcceptResult()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scan waited on a locked row instead of skipping it")
	}
	assert.Equal(t, "rejected", h.count2status(id))
	_, err = h.svc.Apply(ctx, tx, b, TrigAcceptResult, &taker, h.clk.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	h.autoAcceptResult()
	h.requireResultRefundedBy(id, poster, taker, "result_accepted", ActorUser, &taker, 100, before)
	requireLedgerInvariants(t, h.pool)
}

// The race itself: at due_at the taker's accept-result and the 48 h scan run at the same moment, 20 rounds. Every
// round has exactly one refund: either the call is 200 (reason result_accepted) or the scan refunded it (reason
// auto_result_accepted) and the call is 409 ILLEGAL_STATE_TRANSITION.
func TestFR_BT_7_AcceptResultRacesScan_Integration(t *testing.T) {
	h := newPastHarness(t)
	wins := map[string]int{}
	for round := 0; round < 20; round++ {
		poster, taker, id := h.rejectedBounty(100)
		before := h.accSnap(id, poster, taker)
		h.clk.Set(*h.dueOf(id))

		var w *httptest.ResponseRecorder
		var scanErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			w = h.acceptResult(taker, newKey(), id)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, scanErr = h.workerSvc().AutoAcceptResult(context.Background(), h.pool, 50)
		}()
		close(start)
		wg.Wait()
		require.NoError(t, scanErr)

		var reason string
		require.NoError(t, h.pool.QueryRow(context.Background(),
			`SELECT reason FROM bounty_events WHERE bounty_id=$1 AND to_status='refunded'`, id).Scan(&reason))
		wins[reason]++
		switch reason {
		case "result_accepted":
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			h.requireResultRefundedBy(id, poster, taker, "result_accepted", ActorUser, &taker, 100, before)
		case "auto_result_accepted":
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
			h.requireResultRefundedBy(id, poster, taker, "auto_result_accepted", ActorSystem, nil, 100, before)
		default:
			t.Fatalf("unexpected reason %q", reason)
		}
	}
	t.Logf("B12 winners over 20 rounds: %v", wins)
	requireLedgerInvariants(t, h.pool)
}

// An accept-result after due_at that the scan has not reached yet is allowed (same money as the scan, reason
// result_accepted); one second before due_at the scan does not touch the bounty.
func TestFR_BT_7_AcceptResultAfterDue_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, id := h.rejectedBounty(100)
	h.clk.Set(h.dueOf(id).Add(-time.Second))
	before := h.accSnap(id, poster, taker)
	assert.Zero(t, h.autoAcceptResult())
	assert.Equal(t, before, h.accSnap(id, poster, taker))

	h.clk.Advance(time.Minute)
	require.Equal(t, http.StatusOK, h.acceptResult(taker, newKey(), id).Code)
	h.requireResultRefundedBy(id, poster, taker, "result_accepted", ActorUser, &taker, 100, before)
	requireLedgerInvariants(t, h.pool)
}

// Four scans at once over the same due bounties: each is refunded exactly once.
func TestFR_BT_7_ConcurrentScans_Integration(t *testing.T) {
	h := newPastHarness(t)
	var idsDue []string
	for i := 0; i < 6; i++ {
		_, _, id := h.rejectedBounty(100)
		idsDue = append(idsDue, id)
	}
	h.clk.Set(*h.dueOf(idsDue[len(idsDue)-1]))
	var wg sync.WaitGroup
	totals := make([]int, 4)
	for i := range totals {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n, err := h.workerSvc().AutoAcceptResult(context.Background(), h.pool, 2)
			assert.NoError(t, err)
			totals[i] = n
		}(i)
	}
	wg.Wait()
	sum := 0
	for _, n := range totals {
		sum += n
	}
	for _, id := range idsDue {
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
		assert.Equal(t, "refunded", h.count2status(id))
	}
	assert.Equal(t, len(idsDue), sum, "each bounty is refunded by exactly one scan")
	requireLedgerInvariants(t, h.pool)
}

// No second pool connection inside the transaction (AGENTS.md §8): with a pool of 2 connections, 12 concurrent
// accept-results and a scan that refunds 6 due bounties at the same time all finish. The clock runs 60 days back so
// the scan only reaches bounties of such a clock.
func TestFR_BT_7_PoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	h.clk.Set(pastBase())
	var due []string
	for i := 0; i < 6; i++ {
		_, _, id := h.rejectedBounty(10)
		due = append(due, id)
	}
	h.clk.Set(*h.dueOf(due[len(due)-1])) // the 6 are due now; the 12 below are not
	type job struct{ taker, id string }
	var jobs []job
	for i := 0; i < 12; i++ {
		_, tk, id := h.rejectedBounty(10)
		jobs = append(jobs, job{tk, id})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			w := h.call(ctx, http.MethodPost, acceptResultPath(j.id), j.taker, newKey(), nil)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(j)
	}
	wg.Add(1)
	var scanned int
	go func() {
		defer wg.Done()
		var err error
		scanned, err = h.workerSvc().AutoAcceptResult(ctx, h.pool, 2) // 3 pages of 2: the cursor runs under pool pressure too
		assert.NoError(t, err)
	}()
	wg.Wait()
	t.Logf("12 accept-result calls and a scan of 6 due bounties on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	require.Equal(t, map[int]int{http.StatusOK: 12}, codes, "pool exhausted: requests starved for 30 s")
	assert.GreaterOrEqual(t, scanned, len(due))
	for _, id := range due {
		assert.Equal(t, "refunded", h.count2status(id))
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='auto_result_accepted'`, id))
	}
	requireLedgerInvariants(t, h.pool)
}

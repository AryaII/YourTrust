//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func acceptPath(id string) string { return "/api/v1/bounties/" + id + "/accept" }
func rejectPath(id string) string { return "/api/v1/bounties/" + id + "/reject" }

func (h *harness) accept(user, key, id string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, acceptPath(id), user, key, nil)
}

func (h *harness) reject(user, key, id string, body any) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, rejectPath(id), user, key, body)
}

const validRejectReason = "证据与验收标准不符，缺少原始出处链接"

// testEffects gives every rule the timing it may need (tests that drive any trigger through ApplyWith).
var testEffects = Effects{Timing: testTiming, RejectReason: validRejectReason}

func rejectBody() map[string]any { return map[string]any{"reason": validRejectReason} }

// awaitingAcceptance brings a mode=human bounty of reward to pending_acceptance the way production does: publish,
// take and submit through the API, then B9 (precheck passed) through the transition function the ai-result-handler
// calls (FR-BT-5). due_at = clock + 48 h.
func (h *harness) awaitingAcceptance(reward int64) (poster, taker, id string) {
	h.t.Helper()
	poster, taker, id = h.inProgress(reward)
	w := h.submit(taker, newKey(), id, validSubmission())
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(h.t, h.applyIn(h.svc, id, TrigPrecheckPassed, nil))
	return poster, taker, id
}

func (h *harness) dueOf(id string) *time.Time {
	h.t.Helper()
	var d *time.Time
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT due_at FROM bounties WHERE id=$1`, id).Scan(&d))
	return d
}

func (h *harness) autoAccept() int {
	h.t.Helper()
	n, err := h.workerSvc().AutoAccept(context.Background(), h.pool, 50)
	require.NoError(h.t, err)
	return n
}

// accSnap adds what accept and reject write to snapshot: a refused call leaves all of it unchanged.
type accSnap struct {
	snapshot
	takerAvailable int64
	dueAt          *time.Time
	rejectReason   *string
	resultPublicAt *time.Time
}

func (h *harness) accSnap(id, poster, taker string) accSnap {
	h.t.Helper()
	s := accSnap{snapshot: h.snap(id, poster), takerAvailable: h.balance(taker, ledger.KindAvailable)}
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT due_at, reject_reason, result_public_at FROM bounties WHERE id=$1`, id).Scan(&s.dueAt, &s.rejectReason, &s.resultPublicAt))
	return s
}

func (h *harness) requireAccRefused(w *httptest.ResponseRecorder, status int, code oapi.ErrorCode, id, poster, taker string, before accSnap) {
	h.t.Helper()
	require.Equal(h.t, status, w.Code, w.Body.String())
	assert.Equal(h.t, string(code), errCode(h.t, w))
	assert.Equal(h.t, before, h.accSnap(id, poster, taker), "a refused call writes nothing")
}

// requireCompletedBy checks the end of B10 for a mode=human bounty of reward published by a poster funded with
// 3×reward+10: completed, hold released, exactly one event with reason and actor, one bounty.status_changed outbox
// row, P-SETTLE and P-RELEASE once each, the fee kept, the reward with the taker, due_at cleared and
// result_public_at = completion + 30 days.
func (h *harness) requireCompletedBy(id, poster, taker, reason string, actor Actor, actorID *string, reward int64, at time.Time) {
	h.t.Helper()
	t := h.t
	var status, hold string
	var due, pub *time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT status, hold_state, due_at, result_public_at FROM bounties WHERE id=$1`, id).Scan(&status, &hold, &due, &pub))
	assert.Equal(t, []string{"completed", "released"}, []string{status, hold})
	assert.Nil(t, due, "due_at cleared")
	require.NotNil(t, pub)
	assert.True(t, at.Add(30*24*time.Hour).Equal(*pub), "result_public_at = %s + 30 d, got %s", at, pub)

	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND to_status='completed'`, id))
	var actorType string
	var gotActor *string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT actor_type, actor_id FROM bounty_events
		WHERE bounty_id=$1 AND to_status='completed' AND reason=$2`, id, reason).Scan(&actorType, &gotActor))
	assert.Equal(t, string(actor), actorType)
	assert.Equal(t, actorID, gotActor)

	var payload json.RawMessage
	var producer string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload', payload->>'producer' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'to_status'='completed'`, id, EventStatusChanged).Scan(&payload, &producer))
	assert.JSONEq(t, `{"bounty_id":"`+id+`","from_status":"pending_acceptance","to_status":"completed","reason":"`+reason+`","actor_type":"`+string(actor)+`","taker_id":"`+taker+`"}`, string(payload))
	assert.Equal(t, outbox.ProducerServer, producer)

	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":settle"))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
	assert.Zero(t, h.txnCount("bounty:"+id+":refund"))
	assert.Equal(t, int64(1), h.incomeOf(id), "the 1-point fee is never refunded")
	assert.Equal(t, reward, h.balance(taker, ledger.KindAvailable), "the reward goes to the taker")
	assert.Equal(t, 3*reward+10-reward-1, h.balance(poster, ledger.KindAvailable), "hold back, reward and fee gone")
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
}

// B10 by the poster: 200 completed, P-SETTLE (100 to the taker) + P-RELEASE (hold 20 back), fee kept.
func TestFR_BT_6_Accept_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(100)
	assert.Equal(t, int64(100+20), h.balance(poster, ledger.KindFrozen), "reward and hold frozen while pending")
	h.clk.Advance(3 * time.Hour)

	w := h.accept(poster, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r := decode[oapi.BountyStatusResult](t, w)
	assert.Equal(t, id, r.BountyId)
	assert.Equal(t, oapi.BountyStatusResultStatus("completed"), r.Status)

	h.requireCompletedBy(id, poster, taker, "accepted", ActorUser, &poster, 100, h.clk.Now())
	assert.Zero(t, h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status IN
		('in_progress','ai_precheck','pending_acceptance','rejected','arbitrating')`, taker), "E51 slot freed")
	requireLedgerInvariants(t, h.pool)
}

// mode=ai: B10 settles the reward and posts no P-RELEASE (nothing was held).
func TestFR_BT_6_AcceptAI_NoHold_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 100)
	id := h.publishedAI(poster, 50)
	ai := h.aiUser()
	require.Equal(t, http.StatusOK, h.take(ai, newKey(), id).Code)
	require.Equal(t, http.StatusOK, h.submit(ai, newKey(), id, validSubmission()).Code)
	require.NoError(t, h.applyIn(h.svc, id, TrigPrecheckPassed, nil))

	w := h.accept(poster, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	s := h.snap(id, poster)
	assert.Equal(t, []string{"completed", "none"}, []string{s.status, s.holdState})
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":settle"))
	assert.Zero(t, h.txnCount("bounty:"+id+":hold_release"))
	assert.Equal(t, int64(50), h.balance(ai, ledger.KindAvailable))
	assert.Equal(t, int64(49), s.available)
	assert.Zero(t, s.frozen)
	requireLedgerInvariants(t, h.pool)
}

// B11 by the poster: 200 rejected, the trimmed reason stored, due_at = now + 48 h (the B12 timer of FR-BT-7), no
// money moves, one event and one outbox row.
func TestFR_BT_6_Reject_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(100)
	h.clk.Advance(47 * time.Hour)
	before := h.accSnap(id, poster, taker)

	w := h.reject(poster, newKey(), id, map[string]any{"reason": "  " + validRejectReason + "\n"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r := decode[oapi.BountyStatusResult](t, w)
	assert.Equal(t, oapi.BountyStatusResultStatus("rejected"), r.Status)
	assert.Equal(t, int(before.version)+1, r.Version)

	after := h.accSnap(id, poster, taker)
	assert.Equal(t, []string{"rejected", "held"}, []string{after.status, after.holdState})
	require.NotNil(t, after.rejectReason)
	assert.Equal(t, validRejectReason, *after.rejectReason)
	require.NotNil(t, after.dueAt)
	assert.True(t, h.clk.Now().Add(48*time.Hour).Equal(*after.dueAt), "due_at = now + bounty.taker_response_hours")
	assert.Nil(t, after.resultPublicAt)
	assert.Equal(t, before.txns, after.txns, "no posting")
	assert.Equal(t, before.available, after.available)
	assert.Equal(t, before.frozen, after.frozen, "reward and hold stay frozen")
	assert.Equal(t, before.takerAvailable, after.takerAvailable)
	assert.Equal(t, before.events+1, after.events)

	var actorID *string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT actor_id FROM bounty_events
		WHERE bounty_id=$1 AND reason='rejected' AND actor_type='user'`, id).Scan(&actorID))
	assert.Equal(t, &poster, actorID)
	var payload json.RawMessage
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'to_status'='rejected'`, id, EventStatusChanged).Scan(&payload))
	assert.JSONEq(t, `{"bounty_id":"`+id+`","from_status":"pending_acceptance","to_status":"rejected","reason":"rejected","actor_type":"user","taker_id":"`+taker+`"}`, string(payload))

	// the auto-accept scan never touches a rejected bounty, even when its new due_at has passed.
	h.clk.Advance(72 * time.Hour)
	h.autoAccept()
	assert.Equal(t, after.snapshot, h.snap(id, poster))
	requireLedgerInvariants(t, h.pool)
}

// FR-BT-6 "不通过必须写原因（至少 10 字）": a missing, short, long or control-character reason is 400 with field reason;
// a body that is not a JSON object is 400 with field body. Nothing is written.
func TestFR_BT_6_RejectReasonInvalid_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(10)
	before := h.accSnap(id, poster, taker)
	for _, c := range []struct {
		body  any
		field string
	}{
		{map[string]any{}, "reason"},
		{nil, "body"},
		{map[string]any{"reason": "太短了的原因说明"}, "reason"}, // 8 characters
		{map[string]any{"reason": "         证据不足         "}, "reason"},
		{map[string]any{"reason": strings.Repeat("证", 501)}, "reason"},
		{map[string]any{"reason": "原因说明原因说明原因\u0007说明"}, "reason"},
		{map[string]any{"reason": 1234567890123}, "reason"},
		{`"证据与验收标准不符，缺少原始出处链接"`, "body"},
		{`{"reason":`, "body"},
	} {
		w := h.reject(poster, newKey(), id, c.body)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.Equal(t, string(oapi.VALIDATIONFAILED), errCode(t, w), w.Body.String())
		assert.Equal(t, []string{c.field}, errFields(t, w), w.Body.String())
	}
	assert.Equal(t, before, h.accSnap(id, poster, taker))
}

// Only the poster may accept or reject (FR-BT-10 for these two endpoints): the taker and a stranger get 403
// FORBIDDEN; no token 401, unknown or malformed id 404, no Idempotency-Key 400. Nothing is written.
func TestFR_BT_6_Access_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(10)
	stranger := h.user()
	before := h.accSnap(id, poster, taker)
	type op struct {
		name string
		do   func(user, key, id string) *httptest.ResponseRecorder
	}
	for _, o := range []op{
		{"accept", h.accept},
		{"reject", func(user, key, id string) *httptest.ResponseRecorder { return h.reject(user, key, id, rejectBody()) }},
	} {
		h.requireAccRefused(o.do(taker, newKey(), id), http.StatusForbidden, oapi.FORBIDDEN, id, poster, taker, before)
		h.requireAccRefused(o.do(stranger, newKey(), id), http.StatusForbidden, oapi.FORBIDDEN, id, poster, taker, before)
		h.requireAccRefused(o.do(poster, newKey(), ids.NewULID()), http.StatusNotFound, oapi.NOTFOUND, id, poster, taker, before)
		h.requireAccRefused(o.do(poster, newKey(), "not-a-ulid"), http.StatusNotFound, oapi.NOTFOUND, id, poster, taker, before)
		w := o.do("", newKey(), id)
		require.Equal(t, http.StatusUnauthorized, w.Code, o.name)
		h.requireAccRefused(o.do(poster, "", id), http.StatusBadRequest, oapi.IDEMPOTENCYKEYREQUIRED, id, poster, taker, before)
	}
}

// Accept and reject from every status but pending_acceptance: 409 ILLEGAL_STATE_TRANSITION, nothing written. Live
// states are set directly (money frozen as published); terminal states are reached through real transitions.
func TestFR_BT_6_IllegalStates_Integration(t *testing.T) {
	h := newHarness(t)
	for _, s := range AllStatuses {
		if s == StatusPendingAcceptance {
			continue
		}
		t.Run(string(s), func(t *testing.T) {
			poster, taker, id := h.awaitingAcceptance(10)
			switch s {
			case StatusCompleted:
				require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
			case StatusRefunded:
				require.NoError(t, h.applyIn(h.svc, id, TrigForceRefund, nil))
			case StatusCancelled:
				poster, id = h.openBounty(10)
				require.Equal(t, http.StatusOK, h.cancel(poster, newKey(), id).Code)
			case StatusOpen:
				poster, id = h.openBounty(10)
			default:
				_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2 WHERE id=$1`, id, string(s))
				require.NoError(t, err)
			}
			before := h.accSnap(id, poster, taker)
			require.Equal(t, string(s), before.status)
			h.requireAccRefused(h.accept(poster, newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
			h.requireAccRefused(h.reject(poster, newKey(), id, rejectBody()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
		})
	}
	requireLedgerInvariants(t, h.pool)
}

// Replay with the same Idempotency-Key, with and without Redis: the stored 200 comes back with Idempotent-Replayed,
// and nothing moves a second time. A new key afterwards is 409.
func TestFR_BT_6_Replay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		h := buildHarness(t, withRedis)
		for _, name := range []string{"accept", "reject"} {
			poster, taker, id := h.awaitingAcceptance(100)
			do := func(key string) *httptest.ResponseRecorder {
				if name == "accept" {
					return h.accept(poster, key, id)
				}
				return h.reject(poster, key, id, rejectBody())
			}
			key := newKey()
			first := do(key)
			require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			after := h.accSnap(id, poster, taker)
			for i := 0; i < 3; i++ {
				again := do(key)
				require.Equal(t, http.StatusOK, again.Code, again.Body.String())
				assert.JSONEq(t, first.Body.String(), again.Body.String())
				assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
			}
			assert.Equal(t, after, h.accSnap(id, poster, taker), "%s replay changes nothing (redis=%v)", name, withRedis)
			h.requireAccRefused(do(newKey()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, after)
		}
		requireLedgerInvariants(t, h.pool)
	}
}

// 12 concurrent accepts with different keys: one 200, eleven 409, one settlement. Accept racing reject: exactly one
// of them wins and the other is 409.
func TestFR_BT_6_AcceptConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(100)
	codes := h.race(12, func(int) *httptest.ResponseRecorder { return h.accept(poster, newKey(), id) })
	assert.Equal(t, map[string]int{"OK": 1, "Conflict ILLEGAL_STATE_TRANSITION": 11}, codes)
	h.requireCompletedBy(id, poster, taker, "accepted", ActorUser, &poster, 100, h.clk.Now())

	for round := 0; round < 10; round++ {
		poster, _, id := h.awaitingAcceptance(10)
		codes := h.race(2, func(i int) *httptest.ResponseRecorder {
			if i == 0 {
				return h.accept(poster, newKey(), id)
			}
			return h.reject(poster, newKey(), id, rejectBody())
		})
		assert.Equal(t, map[string]int{"OK": 1, "Conflict ILLEGAL_STATE_TRANSITION": 1}, codes)
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='pending_acceptance'`, id))
	}
	requireLedgerInvariants(t, h.pool)
}

// race runs n calls at once and counts "StatusText[ CODE]".
func (h *harness) race(n int, call func(i int) *httptest.ResponseRecorder) map[string]int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[string]int{}
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			w := call(i)
			c := http.StatusText(w.Code)
			if w.Code != http.StatusOK {
				c += " " + errCode(h.t, w)
			}
			mu.Lock()
			codes[c]++
			mu.Unlock()
		}(i)
	}
	close(start)
	wg.Wait()
	return codes
}

// The 48 h scan (B10 auto_accept): a bounty whose due_at is exactly now is completed by the system (P-SETTLE +
// P-RELEASE, reason auto_accepted, no actor id); one due a second later is left alone; a second run is a no-op.
func TestFR_BT_6_AutoAccept_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, id := h.awaitingAcceptance(100)
	h.clk.Advance(time.Second)
	p2, t2, notYet := h.awaitingAcceptance(100)
	due := *h.dueOf(id)
	require.True(t, h.clk.Now().Add(-time.Second).Add(48*time.Hour).Equal(due), "B9 sets due_at = now + 48 h")

	h.clk.Set(due)
	assert.GreaterOrEqual(t, h.autoAccept(), 1)
	h.requireCompletedBy(id, poster, taker, "auto_accepted", ActorSystem, nil, 100, due)
	assert.Equal(t, "pending_acceptance", h.count2status(notYet), "due a second later")

	after := h.accSnap(id, poster, taker)
	before2 := h.accSnap(notYet, p2, t2)
	assert.Zero(t, h.autoAccept(), "nothing due any more")
	assert.Equal(t, after, h.accSnap(id, poster, taker))
	assert.Equal(t, before2, h.accSnap(notYet, p2, t2))

	h.clk.Advance(time.Second)
	assert.Equal(t, 1, h.autoAccept())
	h.requireCompletedBy(notYet, p2, t2, "auto_accepted", ActorSystem, nil, 100, h.clk.Now())
	requireLedgerInvariants(t, h.pool)
}

// B9b (AI pre-check skipped, E54) starts the same 48 h timer and sets ai_precheck_skipped; the scan accepts it.
func TestFR_BT_6_AutoAcceptAfterPrecheckSkipped_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, id := h.inProgress(100)
	require.Equal(t, http.StatusOK, h.submit(taker, newKey(), id, validSubmission()).Code)
	require.NoError(t, h.applyIn(h.svc, id, TrigPrecheckSkipped, nil))
	var skipped bool
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT ai_precheck_skipped FROM bounties WHERE id=$1`, id).Scan(&skipped))
	assert.True(t, skipped)
	due := *h.dueOf(id)
	h.clk.Set(due)
	h.autoAccept()
	h.requireCompletedBy(id, poster, taker, "auto_accepted", ActorSystem, nil, 100, due)
}

// E55, deterministic halves. (1) The scan wins: the poster's accept afterwards is 409 and writes nothing. (2) The
// poster's accept holds the row: the scan skips it instead of waiting, the accept commits with reason accepted, and
// the next scan does not match the completed row.
func TestFR_BT_6_E55_FirstWins_Integration(t *testing.T) {
	h := newPastHarness(t)

	poster, taker, id := h.awaitingAcceptance(100)
	due := *h.dueOf(id)
	h.clk.Set(due)
	h.autoAccept()
	after := h.accSnap(id, poster, taker)
	refused := failures("completed", "completed") // CI-O-010: the refused accept is counted once, with state labels
	h.requireAccRefused(h.accept(poster, newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, after)
	require.Equal(t, refused+1, failures("completed", "completed"))
	h.requireCompletedBy(id, poster, taker, "auto_accepted", ActorSystem, nil, 100, due)

	poster, taker, id = h.awaitingAcceptance(100)
	due = *h.dueOf(id)
	h.clk.Set(due)
	ctx := context.Background()
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	b, err := lockForTransition(ctx, tx, id) // the accept request, in flight
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.autoAccept()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scan waited on a locked row instead of skipping it")
	}
	assert.Equal(t, "pending_acceptance", h.count2status(id))
	_, err = h.svc.ApplyWith(ctx, tx, b, TrigAccept, &poster, h.clk.Now(), Effects{Timing: testTiming})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	h.autoAccept()
	h.requireCompletedBy(id, poster, taker, "accepted", ActorUser, &poster, 100, due)
	requireLedgerInvariants(t, h.pool)
}

// E55, the race itself: at due_at the poster's accept and the 48 h scan run at the same moment, 20 rounds. Every
// round has exactly one winner and one settlement: either the accept is 200 (reason accepted) or the scan completed
// it (reason auto_accepted) and the accept is 409 ILLEGAL_STATE_TRANSITION.
func TestFR_BT_6_E55_AcceptRacesAutoAccept_Integration(t *testing.T) {
	h := newPastHarness(t)
	wins := map[string]int{}
	for round := 0; round < 20; round++ {
		poster, taker, id := h.awaitingAcceptance(100)
		due := *h.dueOf(id)
		h.clk.Set(due)

		var w *httptest.ResponseRecorder
		var scanErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			w = h.accept(poster, newKey(), id)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, scanErr = h.workerSvc().AutoAccept(context.Background(), h.pool, 50)
		}()
		close(start)
		wg.Wait()
		require.NoError(t, scanErr)

		var reason string
		require.NoError(t, h.pool.QueryRow(context.Background(),
			`SELECT reason FROM bounty_events WHERE bounty_id=$1 AND to_status='completed'`, id).Scan(&reason))
		wins[reason]++
		switch reason {
		case "accepted":
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			h.requireCompletedBy(id, poster, taker, "accepted", ActorUser, &poster, 100, due)
		case "auto_accepted":
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
			h.requireCompletedBy(id, poster, taker, "auto_accepted", ActorSystem, nil, 100, due)
		default:
			t.Fatalf("unexpected reason %q", reason)
		}
	}
	t.Logf("E55 winners over 20 rounds: %v", wins)
	requireLedgerInvariants(t, h.pool)
}

// Reject at the 48 h boundary: one second before due_at it is accepted (and the scan then leaves the rejected
// bounty alone); at due_at the poster has not acted within 48 h, so the reject is 409 and writes nothing, and the
// scan completes the bounty (docs/contract-issues.md CI-A-005). An accept after due_at that the scan has not
// reached yet is allowed: same money as the auto-accept, reason accepted.
func TestFR_BT_6_E55_RejectAtBoundary_Integration(t *testing.T) {
	h := newPastHarness(t)

	poster, taker, id := h.awaitingAcceptance(100)
	h.clk.Set(h.dueOf(id).Add(-time.Second))
	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)
	h.clk.Advance(time.Second)
	h.autoAccept()
	assert.Equal(t, "rejected", h.count2status(id))
	assert.Zero(t, h.balance(taker, ledger.KindAvailable), "a rejected bounty pays nothing yet")

	poster, taker, id = h.awaitingAcceptance(100)
	due := *h.dueOf(id)
	h.clk.Set(due)
	before := h.accSnap(id, poster, taker)
	w := h.reject(poster, newKey(), id, rejectBody())
	h.requireAccRefused(w, http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
	assert.Equal(t, "验收期已过，系统已视为验收通过", decode[map[string]any](t, w)["message"])
	h.autoAccept()
	h.requireCompletedBy(id, poster, taker, "auto_accepted", ActorSystem, nil, 100, due)

	poster, taker, id = h.awaitingAcceptance(100)
	h.clk.Set(h.dueOf(id).Add(time.Minute))
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
	h.requireCompletedBy(id, poster, taker, "accepted", ActorUser, &poster, 100, h.clk.Now())
	requireLedgerInvariants(t, h.pool)
}

// Four scans at once over the same due bounties: each is completed exactly once.
func TestFR_BT_6_AutoAcceptConcurrentScans_Integration(t *testing.T) {
	h := newPastHarness(t)
	type party struct{ poster, taker, id string }
	var ps []party
	for i := 0; i < 6; i++ {
		p, tk, id := h.awaitingAcceptance(100)
		ps = append(ps, party{p, tk, id})
	}
	due := *h.dueOf(ps[len(ps)-1].id)
	h.clk.Set(due)
	var wg sync.WaitGroup
	totals := make([]int, 4)
	for i := range totals {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n, err := h.workerSvc().AutoAccept(context.Background(), h.pool, 2)
			assert.NoError(t, err)
			totals[i] = n
		}(i)
	}
	wg.Wait()
	for _, p := range ps {
		assert.Equal(t, int64(1), h.txnCount("bounty:"+p.id+":settle"))
		assert.Equal(t, "completed", h.count2status(p.id))
	}
	sum := 0
	for _, n := range totals {
		sum += n
	}
	assert.Equal(t, len(ps), sum, "each bounty is completed by exactly one scan")
	requireLedgerInvariants(t, h.pool)
}

// No second pool connection inside the transaction (AGENTS.md §8): with a pool of 2 connections, 12 concurrent
// requests (6 accepts, 6 rejects) and a scan that auto-accepts 6 due bounties at the same time all finish. The clock
// runs 60 days back (as the other scan tests) so the scan only reaches bounties of such a clock.
func TestFR_BT_6_PoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	h.clk.Set(pastBase())
	var due []string
	for i := 0; i < 6; i++ {
		_, _, id := h.awaitingAcceptance(10)
		due = append(due, id)
	}
	h.clk.Set(*h.dueOf(due[len(due)-1])) // the 6 are due now; the 12 below are not
	type job struct{ poster, id string }
	var jobs []job
	for i := 0; i < 12; i++ {
		p, _, id := h.awaitingAcceptance(10)
		jobs = append(jobs, job{p, id})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j job) {
			defer wg.Done()
			path, body := acceptPath(j.id), any(nil)
			if i%2 == 1 {
				path, body = rejectPath(j.id), any(rejectBody())
			}
			w := h.call(ctx, http.MethodPost, path, j.poster, newKey(), body)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(i, j)
	}
	wg.Add(1)
	var scanned int
	go func() {
		defer wg.Done()
		var err error
		scanned, err = h.workerSvc().AutoAccept(ctx, h.pool, 2) // 3 pages of 2: the cursor runs under pool pressure too
		assert.NoError(t, err)
	}()
	wg.Wait()
	t.Logf("12 accept/reject calls and a scan of 6 due bounties on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	require.Equal(t, map[int]int{http.StatusOK: 12}, codes, "pool exhausted: requests starved for 30 s")
	assert.GreaterOrEqual(t, scanned, len(due))
	for _, id := range due {
		assert.Equal(t, "completed", h.count2status(id))
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='auto_accepted'`, id))
	}
	requireLedgerInvariants(t, h.pool)
}

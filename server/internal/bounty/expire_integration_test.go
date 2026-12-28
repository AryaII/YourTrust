//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// pastBase is the clock of the deadline-scan tests: 60 days before real time. The scan reads the whole namespace
// database, and other packages' integration tests create live bounties (deadline ≥ real now + 24 h) at the same
// time. With the clock this far back, a scan in these tests only reaches bounties published under such a clock.
func pastBase() time.Time { return time.Now().UTC().Add(-60 * 24 * time.Hour).Truncate(time.Second) }

func newPastHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.clk.Set(pastBase())
	return h
}

// workerSvc is the service as cmd/worker builds it (no Directory, no gates), on the harness clock.
func (h *harness) workerSvc() *Service {
	return NewService(Deps{Pool: h.pool, Clock: h.clk})
}

func (h *harness) expire() int {
	h.t.Helper()
	n, err := h.workerSvc().ExpireDeadlines(context.Background(), h.pool, 50)
	require.NoError(h.t, err)
	return n
}

// requireRefundedBy checks the end of B3 or B6 for a mode=human bounty: refunded, version+1, hold released, one
// system event with reason, a bounty.status_changed outbox row, P-REFUND and P-RELEASE exactly once
// each, the fee kept, and the poster back at fundedWith − fee.
func (h *harness) requireRefundedBy(id, poster, from, reason string, fundedWith int64) {
	h.t.Helper()
	t := h.t
	var status, hold string
	var version int32
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT status, hold_state, version FROM bounties WHERE id=$1`, id).
		Scan(&status, &hold, &version))
	assert.Equal(t, []string{"refunded", "released"}, []string{status, hold})

	var actorType string
	var actorID *string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT actor_type, actor_id FROM bounty_events
		WHERE bounty_id=$1 AND reason=$2`, id, reason).Scan(&actorType, &actorID))
	assert.Equal(t, "system", actorType)
	assert.Nil(t, actorID)

	var payload json.RawMessage
	var producer string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload', payload->>'producer' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'to_status'='refunded'`, id, EventStatusChanged).Scan(&payload, &producer))
	takerField := "" // B3 (from open) has no taker; B6 names the taker it ended (CI-B-028 (3))
	var tk *string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT taker_id FROM bounties WHERE id=$1`, id).Scan(&tk))
	if from == "open" {
		assert.Nil(t, tk)
	} else {
		require.NotNil(t, tk)
		takerField = `,"taker_id":"` + *tk + `"`
	}
	assert.JSONEq(t, `{"bounty_id":"`+id+`","from_status":"`+from+`","to_status":"refunded","reason":"`+reason+`","actor_type":"system"`+takerField+`}`, string(payload))
	assert.Equal(t, outbox.ProducerServer, producer, "bounty.events lists only server (CI-A-004)")

	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
	assert.Equal(t, int64(1), h.incomeOf(id), "the 1-point fee is never refunded")
	assert.Equal(t, fundedWith-1, h.balance(poster, ledger.KindAvailable))
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
}

// E2 (no-taker half), B3: an open bounty past its deadline is refunded by the scan with reason no_taker. A bounty
// whose deadline is exactly now is due (deadline <= now); one a second in the future is not.
func TestFR_BT_4_E2_NoTakerRefund_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.published(poster, 100)
	other := h.user()
	h.fund(other, 1000)
	h.clk.Advance(time.Hour)
	notYet := h.published(other, 100)

	h.clk.Set(h.deadlineOf(id))
	assert.GreaterOrEqual(t, h.expire(), 1)
	h.requireRefundedBy(id, poster, "open", "no_taker", 1000)
	assert.Equal(t, "open", h.snap(notYet, other).status, "deadline in the future")
	requireLedgerInvariants(t, h.pool)
}

// E2 for a mode=ai bounty: refunded without a P-RELEASE (nothing was held).
func TestFR_BT_4_E2_NoTakerRefundAI_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster := h.user()
	h.fund(poster, 100)
	id := h.publishedAI(poster, 50)
	h.clk.Set(h.deadlineOf(id).Add(time.Minute))
	h.expire()
	s := h.snap(id, poster)
	assert.Equal(t, []string{"refunded", "none"}, []string{s.status, s.holdState})
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Zero(t, h.txnCount("bounty:"+id+":hold_release"))
	assert.Equal(t, int64(99), s.available)
	assert.Zero(t, s.frozen)
}

// E3, B6: an in_progress bounty without a submission is refunded at the deadline with reason deadline_missed. The
// taker gets nothing; the taker's unfinished count drops (E51 frees a slot).
func TestFR_BT_4_E3_DeadlineMissedRefund_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, id := h.inProgress(100)
	h.clk.Set(h.deadlineOf(id).Add(time.Second))
	assert.GreaterOrEqual(t, h.expire(), 1)
	h.requireRefundedBy(id, poster, "in_progress", "deadline_missed", 3*100+10)
	assert.Zero(t, h.balance(taker, ledger.KindAvailable))
	assert.Zero(t, h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status='in_progress'`, taker))
	requireLedgerInvariants(t, h.pool)
}

// Only open and in_progress are scanned: a submitted (ai_precheck) bounty past its deadline is left alone, and so
// are pending_acceptance and rejected (their 48 h timers belong to FR-BT-6 and FR-BT-7).
func TestFR_BT_4_ExpireOnlyOpenAndInProgress_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, taker, submitted := h.inProgress(10)
	require.Equal(t, http.StatusOK, h.submit(taker, newKey(), submitted, validSubmission()).Code)
	_, _, pending := h.inProgress(10)
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status='pending_acceptance' WHERE id=$1`, pending)
	require.NoError(t, err)
	before := h.snap(submitted, poster)

	h.clk.Set(h.deadlineOf(pending).Add(time.Hour))
	h.expire()
	assert.Equal(t, before, h.snap(submitted, poster))
	assert.Equal(t, "pending_acceptance", h.count2status(pending))
}

func (h *harness) count2status(id string) string {
	var s string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT status FROM bounties WHERE id=$1`, id).Scan(&s))
	return s
}

// Running the scan again changes nothing: no second event, posting or outbox row, and it reports 0 moved.
func TestFR_BT_4_ExpireTwiceNoop_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, id := h.openBounty(10)
	h.clk.Set(h.deadlineOf(id).Add(time.Second))
	h.expire()
	after := h.snap(id, poster)
	assert.Zero(t, h.expire(), "nothing is due any more")
	assert.Equal(t, after, h.snap(id, poster))
}

// A row held by another transaction (a request in flight) is skipped, not waited for, and is refunded on the next
// run once the lock is gone. A refusal of the cancel that raced it would see refunded (409).
func TestFR_BT_4_ExpireSkipsLockedRow_Integration(t *testing.T) {
	h := newPastHarness(t)
	poster, id := h.openBounty(10)
	h.clk.Set(h.deadlineOf(id).Add(time.Second))
	ctx := context.Background()
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = lockForTransition(ctx, tx, id)
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.expire()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scan waited on a locked row instead of skipping it")
	}
	assert.Equal(t, "open", h.count2status(id))
	require.NoError(t, tx.Rollback(ctx))

	h.expire()
	h.requireRefundedBy(id, poster, "open", "no_taker", 3*10+10)
}

// Four scans at once over the same due bounties (two workers, overlapping ticks): every bounty is refunded exactly
// once and the money invariants hold.
func TestFR_BT_4_ExpireConcurrentScans_Integration(t *testing.T) {
	h := newPastHarness(t)
	type b struct{ poster, id string }
	var bs []b
	for i := 0; i < 8; i++ {
		p, id := h.openBounty(10)
		bs = append(bs, b{p, id})
	}
	for i := 0; i < 4; i++ {
		_, _, id := h.inProgress(10)
		bs = append(bs, b{"", id})
	}
	h.clk.Advance(72 * time.Hour)
	var wg sync.WaitGroup
	total := 0
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := h.workerSvc().ExpireDeadlines(context.Background(), h.pool, 3)
			assert.NoError(t, err)
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.GreaterOrEqual(t, total, len(bs))
	for _, x := range bs {
		assert.Equal(t, "refunded", h.count2status(x.id))
		assert.Equal(t, int64(1), h.txnCount("bounty:"+x.id+":refund"), x.id)
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND to_status='refunded'`, x.id))
	}
	requireLedgerInvariants(t, h.pool)
}

// E53 race at the boundary: at now == deadline both B5 (now ≤ deadline) and B6 (deadline ≤ now) are legal. A submit
// and the scan race; exactly one wins. Either the bounty is ai_precheck with one submission and no refund, or it is
// refunded, the submit got 409, and there is no submission.
func TestFR_BT_4_E53_SubmitRacesExpiry_Integration(t *testing.T) {
	h := newPastHarness(t)
	for round := 0; round < 10; round++ {
		_, taker, id := h.inProgress(10)
		h.clk.Set(h.deadlineOf(id))
		var wg sync.WaitGroup
		var code int
		wg.Add(2)
		go func() {
			defer wg.Done()
			code = h.submit(taker, newKey(), id, validSubmission()).Code
		}()
		go func() {
			defer wg.Done()
			_, err := h.workerSvc().ExpireDeadlines(context.Background(), h.pool, 50)
			assert.NoError(t, err)
		}()
		wg.Wait()
		// the scan may have skipped the row the submit held; finish what it left
		h.expire()
		subs := h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id)
		refunds := h.txnCount("bounty:" + id + ":refund")
		switch h.count2status(id) {
		case "ai_precheck":
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, []int64{1, 0}, []int64{subs, refunds})
		case "refunded":
			assert.Equal(t, http.StatusConflict, code)
			assert.Equal(t, []int64{0, 1}, []int64{subs, refunds})
		default:
			t.Fatalf("round %d: unexpected status %s", round, h.count2status(id))
		}
		h.clk.Set(pastBase())
	}
	requireLedgerInvariants(t, h.pool)
}

// A transition that fails for one bounty does not stop the scan: the others are refunded and the error names the
// failing one. The failing bounty is left untouched (Apply's savepoint and the per-bounty transaction).
func TestFR_BT_4_ExpireContinuesAfterFailure_Integration(t *testing.T) {
	h := newPastHarness(t)
	_, good := h.openBounty(10)
	poster, bad := h.openBounty(10)
	// Corrupt the bad one: a reward far above what is frozen, so the ledger refuses its P-REFUND (a user account
	// would go negative).
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET reward = reward + 1000000 WHERE id=$1`, bad)
	require.NoError(t, err)
	// If the test stops early, repair the row anyway: a corrupt due bounty left in the shared database would make
	// every later scan in any test report an error.
	t.Cleanup(func() {
		_, _ = h.pool.Exec(context.Background(), `UPDATE bounties SET reward = reward - 1000000 WHERE id=$1 AND reward > 1000000`, bad)
	})
	before := h.snap(bad, poster)
	h.clk.Advance(72 * time.Hour)

	n, err := h.workerSvc().ExpireDeadlines(context.Background(), h.pool, 50)
	require.Error(t, err)
	assert.Contains(t, err.Error(), bad)
	assert.GreaterOrEqual(t, n, 1)
	assert.Equal(t, "refunded", h.count2status(good))
	assert.Equal(t, before, h.snap(bad, poster))

	// repair: the next run refunds it
	_, err = h.pool.Exec(context.Background(), `UPDATE bounties SET reward = reward - 1000000 WHERE id=$1 AND reward > 1000000`, bad)
	require.NoError(t, err)
	h.expire()
	assert.Equal(t, "refunded", h.count2status(bad))
}

// A block of due rows that are busy (held by other transactions) at the head of the order, as many as the batch
// size, does not hide the due bounties behind them: the cursor pages past them in the same run.
func TestFR_BT_4_ExpireNotStarvedByBusyHead_Integration(t *testing.T) {
	h := newPastHarness(t)
	ctx := context.Background()
	var busy []string
	for i := 0; i < 3; i++ {
		_, id := h.openBounty(10)
		busy = append(busy, id)
	}
	h.clk.Advance(time.Hour) // later deadlines: ordered after the busy ones
	var behind []string
	for i := 0; i < 4; i++ {
		_, id := h.openBounty(10)
		behind = append(behind, id)
	}
	for _, id := range busy {
		tx, err := h.pool.Begin(ctx)
		require.NoError(t, err)
		_, err = lockForTransition(ctx, tx, id)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
	}
	h.clk.Advance(72 * time.Hour)

	_, err := h.workerSvc().ExpireDeadlines(ctx, h.pool, 3) // batch size = number of busy rows
	require.NoError(t, err)
	for _, id := range behind {
		assert.Equal(t, "refunded", h.count2status(id), "due bounty behind the busy block")
	}
	for _, id := range busy {
		assert.Equal(t, "open", h.count2status(id), "busy rows are skipped, not waited for")
	}
}

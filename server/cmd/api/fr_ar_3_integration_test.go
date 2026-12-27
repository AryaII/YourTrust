//go:build integration

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wreconcile "github.com/AryaII/yourtrust/server/cmd/worker/reconcile"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-3, E8 (PRD 3.5; docs/state-machines.md §2 A4–A6, §1 B16, §7 P-MEDIATE; docs/conventions.md §3): up to three
// mediation rounds; the taker is offered 70 %, 60 %, 50 % of the reward. Any one acceptance ends the case (B16: P-MEDIATE
// of the reward by the round's ratio, P-RELEASE of the hold); both parties rejecting opens the next round, and after
// the third the case goes to the arbitrators' vote. The deemed acceptance at the deadline (the scan) is FR-AR-4.

// mediating assigns three arbitrators to an accepted case and moves it to mediating round n as A3 (and A5) would, a
// fixture until FR-AR-4's submitStatement: earlier rounds are stored as rejected by both, round n is open with a
// deadline of 48 h. Returns the three arbitrators.
func (h *arbHarness) mediating(c arbCase, n int) []string {
	h.t.Helper()
	res, err := h.assigner(c.claim, h.arbitrators(3)...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(h.t, err)
	require.Len(h.t, res.ArbitratorIDs, 3, res.Skip)
	deadline := h.clk.Now().Add(48 * time.Hour)
	for i := 1; i <= n; i++ {
		resp := any("reject")
		if i == n {
			resp = nil
		}
		h.exec(`INSERT INTO arbitration_rounds (id, arbitration_id, n, ratio, poster_resp, taker_resp, deadline)
			VALUES ($1, $2, $3, $4, $5, $5, $6)`, ids.NewULID(), c.arb, i, []int{70, 60, 50}[i-1], resp, deadline)
	}
	h.exec(`UPDATE arbitrations SET status = 'mediating', round = $2, due_at = $3 WHERE id = $1`, c.arb, n, deadline)
	return res.ArbitratorIDs
}

func (h *arbHarness) mediate(user, key, arb, resp string) *httptest.ResponseRecorder {
	return h.send(http.MethodPost, "/api/v1/arbitrations/"+arb+"/mediation", user, key, `{"response":"`+resp+`"}`)
}

func (h *arbHarness) respond(user, arb, resp string) oapi.ArbitrationView {
	h.t.Helper()
	w := h.mediate(user, ids.NewULID(), arb, resp)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return arbView(h.t, w)
}

// reconciled runs the production reconciliation (cmd/worker/reconcile) for the poster and the taker of c and returns
// its diffs, minus the one line the harness itself causes: h.fund credits the poster reward + 1 + hold with a P-TOPUP
// that has no topup_orders row behind it (orders are whole yuan, 10 points each), so the poster's available balance is
// always expected exactly that much lower than it is. Any other difference, or a different amount, stays.
func (h *arbHarness) reconciled(c arbCase) []string {
	h.t.Helper()
	return h.reconciledWith(c)
}

// reconciledWith is reconciled with more users in the run (the arbitrators of a case closed for the taker, B14).
func (h *arbHarness) reconciledWith(c arbCase, more ...string) []string {
	h.t.Helper()
	reward := h.count(`SELECT reward FROM bounties WHERE id = $1`, c.id)
	var out []string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		rep, err := wreconcile.InTx(context.Background(), tx, append([]string{c.poster, c.taker}, more...), h.clk.Now())
		funded := reward + 1 + reward*20/100
		for _, d := range rep.Diffs {
			if d.Kind == ledger.DiffAvailable && d.Ref == c.poster && d.Actual-d.Expected == funded {
				continue
			}
			out = append(out, d.String())
		}
		return err
	}))
	return out
}

// mediatedClose is "<status>|<outcome>|<closed_by>|<compensation>|<round>" of the case and the arbitration.closed
// payload's ratio and rounds.
func (h *arbHarness) mediatedClose(c arbCase) (string, string) {
	return h.str(`SELECT status || '|' || outcome || '|' || closed_by || '|' || compensation || '|' || round FROM arbitrations WHERE id = $1`, c.arb),
		h.str(`SELECT (payload->'payload'->>'ratio') || '|' || (payload->'payload'->>'rounds') || '|' || (payload->'payload'->>'closed_by') FROM outbox_events
			WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id)
}

// TestFR_AR_3_AcceptRound1_Integration: reward 100, hold 20, round 1 (70 %). The poster accepts: the case closes at
// once (outcome mediated, closed_by mediation, no compensation); B16 completes the bounty, the taker gets 70, the
// poster gets 30 of the reward back and the hold of 20; bounty.status_changed reason mediated, arbitration.closed
// with ratio 70; the reconciliation of both parties finds nothing (P-MEDIATE is modelled).
func TestFR_AR_3_AcceptRound1_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	h.mediating(c, 1)
	takerBefore := h.balance(c.taker, "available")
	require.Equal(t, int64(0), h.balance(c.poster, "available"))
	require.Equal(t, int64(120), h.balance(c.poster, "frozen"))

	v := h.respond(c.poster, c.arb, "accept")
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, v.Status)
	require.NotNil(t, v.Outcome)
	assert.Equal(t, oapi.ArbitrationViewOutcomeMediated, *v.Outcome)
	require.NotNil(t, v.ClosedBy)
	assert.Equal(t, oapi.ArbitrationViewClosedByMediation, *v.ClosedBy)
	assert.Equal(t, oapi.ArbitrationViewMyRolePoster, v.MyRole)
	assert.Empty(t, v.AllowedActions)
	require.Len(t, v.Rounds, 1)
	require.NotNil(t, v.Rounds[0].MyResponse)
	assert.Equal(t, oapi.ArbRoundMyResponse("accept"), *v.Rounds[0].MyResponse)
	assert.Nil(t, v.Rounds[0].OtherResponse)

	row, ev := h.mediatedClose(c)
	assert.Equal(t, "closed|mediated|mediation|0|1", row)
	assert.Equal(t, "70|1|mediation", ev)
	assert.Equal(t, "completed|released", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	assert.Equal(t, "arbitrating>completed:mediated", h.str(`SELECT from_status || '>' || to_status || ':' || reason FROM bounty_events
		WHERE bounty_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, c.id))
	assert.Equal(t, takerBefore+70, h.balance(c.taker, "available"))
	assert.Equal(t, int64(50), h.balance(c.poster, "available"), "30 of the reward and the hold of 20")
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':mediate'`, c.id))
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':compensate'`, c.id))
	assert.Empty(t, h.reconciled(c))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_3_RejectThenAccept_Integration: in round 1 the taker rejects (nothing else happens: the poster has not
// answered, the case stays mediating and the poster may still accept or reject), then the poster accepts: closed at
// 70 %. Reward 15: the taker gets floor(10.5) = 10, the poster 5 + the hold of 3.
func TestFR_AR_3_RejectThenAccept_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(15)
	h.mediating(c, 1)
	takerBefore := h.balance(c.taker, "available")

	v := h.respond(c.taker, c.arb, "reject")
	assert.Equal(t, oapi.ArbitrationViewStatusMediating, v.Status)
	assert.Empty(t, v.AllowedActions, "the taker has answered this round")
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1 AND biz_key NOT LIKE '%:publish'`, c.id))
	pv := arbView(t, h.getArb(c.poster, c.arb))
	assert.ElementsMatch(t, []oapi.ArbitrationViewAllowedActions{"mediation_accept", "mediation_reject"}, pv.AllowedActions)
	require.NotNil(t, pv.Rounds[0].OtherResponse)
	assert.Equal(t, oapi.ArbRoundOtherResponse("reject"), *pv.Rounds[0].OtherResponse)

	h.respond(c.poster, c.arb, "accept")
	row, ev := h.mediatedClose(c)
	assert.Equal(t, "closed|mediated|mediation|0|1", row)
	assert.Equal(t, "70|1|mediation", ev)
	assert.Equal(t, takerBefore+10, h.balance(c.taker, "available"))
	assert.Equal(t, int64(5+3), h.balance(c.poster, "available"))
	assert.Empty(t, h.reconciled(c))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_3_RoundsThenDeciding_Integration: both parties reject round 1 → round 2 at 60 % with a new 48 h deadline
// (A5); both reject round 2 → round 3 at 50 %; both reject round 3 → deciding with due_at = now + 48 h (A6). Each step
// writes arbitration.status_changed; no point moves; the arbitrators may then vote.
func TestFR_AR_3_RoundsThenDeciding_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.mediating(c, 1)
	txns := h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, c.id)

	for _, step := range []struct {
		next  int
		ratio oapi.ArbRoundRatio
	}{{2, 60}, {3, 50}} {
		h.clk.Advance(time.Hour)
		h.respond(c.poster, c.arb, "reject")
		v := h.respond(c.taker, c.arb, "reject")
		assert.Equal(t, oapi.ArbitrationViewStatusMediating, v.Status)
		assert.Equal(t, step.next, v.Round)
		require.Len(t, v.Rounds, step.next)
		last := v.Rounds[step.next-1]
		assert.Equal(t, step.ratio, last.Ratio)
		assert.Nil(t, last.MyResponse)
		assert.True(t, last.Deadline.Equal(h.clk.Now().Add(48*time.Hour)), last.Deadline)
		require.NotNil(t, v.DueAt)
		assert.True(t, v.DueAt.Equal(last.Deadline))
		assert.ElementsMatch(t, []oapi.ArbitrationViewAllowedActions{"mediation_accept", "mediation_reject"}, v.AllowedActions)
	}
	h.clk.Advance(time.Hour)
	h.respond(c.taker, c.arb, "reject")
	v := h.respond(c.poster, c.arb, "reject")
	assert.Equal(t, oapi.ArbitrationViewStatusDeciding, v.Status)
	assert.Equal(t, 3, v.Round)
	require.NotNil(t, v.DueAt)
	assert.True(t, v.DueAt.Equal(h.clk.Now().Add(48*time.Hour)))
	assert.Empty(t, v.AllowedActions)

	assert.Equal(t, "mediating>mediating:2,mediating>mediating:3,mediating>deciding:3", h.str(`SELECT string_agg(
		(payload->'payload'->>'from_status') || '>' || (payload->'payload'->>'to_status') || ':' || (payload->'payload'->>'round'), ',' ORDER BY created_at, id)
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed'
		AND payload->'payload'->>'from_status' = 'mediating'`, c.id))
	assert.Equal(t, txns, h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, c.id), "no point moves")
	assert.Equal(t, int64(120), h.balance(c.poster, "frozen"))
	av := arbView(t, h.getArb(arbs[0], c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"vote", "recuse"}, av.AllowedActions)
}

// TestFR_AR_3_AcceptRound3_Integration: the third round offers 50 %. Reward 15, hold 3: the taker accepts, gets
// floor(7.5) = 7, the poster 8 + 3.
func TestFR_AR_3_AcceptRound3_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(15)
	h.mediating(c, 3)
	takerBefore := h.balance(c.taker, "available")
	h.respond(c.taker, c.arb, "accept")
	row, ev := h.mediatedClose(c)
	assert.Equal(t, "closed|mediated|mediation|0|3", row)
	assert.Equal(t, "50|3|mediation", ev)
	assert.Equal(t, takerBefore+7, h.balance(c.taker, "available"))
	assert.Equal(t, int64(8+3), h.balance(c.poster, "available"))
	assert.Empty(t, h.reconciled(c))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_3_WhoMayRespond_Integration: an arbitrator, a stranger → 403; unknown and malformed ids → 404; no login →
// 401; a body that is not accept|reject → 400; a case that is not mediating → 409; a second answer in the same round
// → 409; the same Idempotency-Key replays the first answer. Nothing is written by a refusal.
func TestFR_AR_3_WhoMayRespond_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.mediating(c, 1)
	snap := h.caseWritten(c)

	for name, w := range map[string]*httptest.ResponseRecorder{
		"arbitrator": h.mediate(arbs[0], ids.NewULID(), c.arb, "accept"),
		"stranger":   h.mediate(h.user(), ids.NewULID(), c.arb, "accept"),
	} {
		assert.Equal(t, http.StatusForbidden, w.Code, name)
	}
	assert.Equal(t, http.StatusNotFound, h.mediate(c.poster, ids.NewULID(), ids.NewULID(), "accept").Code)
	assert.Equal(t, http.StatusNotFound, h.mediate(c.poster, ids.NewULID(), "not-a-ulid", "accept").Code)
	assert.Equal(t, http.StatusUnauthorized, h.mediate("", ids.NewULID(), c.arb, "accept").Code)
	for _, body := range []string{`{}`, `{"response":"maybe"}`, `[]`} {
		w := h.send(http.MethodPost, "/api/v1/arbitrations/"+c.arb+"/mediation", c.poster, ids.NewULID(), body)
		assert.Equal(t, http.StatusBadRequest, w.Code, body)
	}
	assert.Equal(t, snap, h.caseWritten(c))

	key := ids.NewULID()
	first := h.mediate(c.poster, key, c.arb, "reject")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	again := h.mediate(c.poster, key, c.arb, "reject")
	assert.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	assert.JSONEq(t, first.Body.String(), again.Body.String())
	for _, resp := range []string{"reject", "accept"} {
		w := h.mediate(c.poster, ids.NewULID(), c.arb, resp)
		assert.Equal(t, http.StatusConflict, w.Code, resp)
		assert.Contains(t, w.Body.String(), "ILLEGAL_STATE_TRANSITION")
	}
	assert.Equal(t, "reject|-", h.str(`SELECT COALESCE(poster_resp, '-') || '|' || COALESCE(taker_resp, '-') FROM arbitration_rounds WHERE arbitration_id = $1`, c.arb))

	other := h.accepted(100) // accepted, then awaiting_statements: no mediation yet
	w := h.mediate(other.poster, ids.NewULID(), other.arb, "accept")
	assert.Equal(t, http.StatusConflict, w.Code)
	_, err := h.assigner(other.claim, h.arbitrators(3)...).Assign(context.Background(), h.pool, other.arb)
	require.NoError(t, err)
	w = h.mediate(other.taker, ids.NewULID(), other.arb, "accept")
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "awaiting_statements", h.str(`SELECT status FROM arbitrations WHERE id = $1`, other.arb))
}

// TestFR_AR_3_E8_DeadlinePassed_Integration: E8 — at the round's deadline a party that has not answered is deemed to
// accept (the scan closes the case, FR-AR-4). Before the scan runs, a rejection is 409 and writes nothing (it must not
// reopen what the deadline settled; CI-A-025 (2)) and only mediation_accept is offered; an acceptance is taken and
// closes the case exactly as the scan would.
func TestFR_AR_3_E8_DeadlinePassed_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	h.mediating(c, 1)
	h.respond(c.taker, c.arb, "reject")
	h.clk.Advance(48 * time.Hour)
	snap := h.caseWritten(c)

	v := arbView(t, h.getArb(c.poster, c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"mediation_accept"}, v.AllowedActions)
	w := h.mediate(c.poster, ids.NewULID(), c.arb, "reject")
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "ILLEGAL_STATE_TRANSITION")
	assert.Equal(t, snap, h.caseWritten(c), "nothing written")
	assert.Equal(t, "reject|-", h.str(`SELECT COALESCE(taker_resp, '-') || '|' || COALESCE(poster_resp, '-') FROM arbitration_rounds WHERE arbitration_id = $1`, c.arb))

	h.respond(c.poster, c.arb, "accept")
	row, _ := h.mediatedClose(c)
	assert.Equal(t, "closed|mediated|mediation|0|1", row)
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_3_ConcurrentAnswers_Integration: 12 acceptances (6 by each party, 12 keys) on a pool of 2 connections
// (AGENTS.md §8): exactly one closes the case, eleven get 409; one P-MEDIATE, one P-RELEASE, one arbitration.closed.
func TestFR_AR_3_ConcurrentAnswers_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c := h.accepted(100)
	h.mediating(c, 1)
	takerBefore := h.balance(c.taker, "available")

	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			u := c.poster
			if i%2 == 1 {
				u = c.taker
			}
			codes[i] = h.mediate(u, ids.NewULID(), c.arb, "accept").Code
		}(i)
	}
	wg.Wait()
	n := map[int]int{}
	for _, code := range codes {
		n[code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 1, http.StatusConflict: 11}, n)
	row, _ := h.mediatedClose(c)
	assert.Equal(t, "closed|mediated|mediation|0|1", row)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':mediate'`, c.id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':hold_release'`, c.id))
	assert.Equal(t, takerBefore+70, h.balance(c.taker, "available"))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_3_ReconcileMediated_Integration: the reconciliation rebuilds P-MEDIATE from the bounty and the case's ratio
// (CI-A-024, FR-AR-3 half). A mediated bounty reconciles clean; with the stored ratio changed by hand (60 instead of
// 70, inside a rolled-back transaction) both parties show a balance difference.
func TestFR_AR_3_ReconcileMediated_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	h.mediating(c, 1)
	h.respond(c.taker, c.arb, "accept")
	require.Empty(t, h.reconciled(c))

	ctx := context.Background()
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `UPDATE arbitration_rounds SET ratio = 60 WHERE arbitration_id = $1`, c.arb)
	require.NoError(t, err)
	rep, err := wreconcile.InTx(ctx, tx, []string{c.poster, c.taker}, h.clk.Now())
	require.NoError(t, err)
	gap := map[string]int64{} // actual − expected of each user's available balance
	for _, d := range rep.Diffs {
		require.Equal(t, ledger.DiffAvailable, d.Kind, "%v", rep.Diffs)
		gap[d.Ref] = d.Actual - d.Expected
	}
	// At 60 % the taker should have got 60, not 70: 10 too many; the poster 10 too few (beyond the harness's funding of
	// 100 + 1 + 20 without a top-up order, see reconciled).
	assert.Equal(t, map[string]int64{c.taker: 10, c.poster: 121 - 10}, gap)
}

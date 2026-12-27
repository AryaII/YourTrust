//go:build integration

package main

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wreconcile "github.com/AryaII/yourtrust/server/cmd/worker/reconcile"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-5, E9 (PRD 3.5; docs/state-machines.md §1 B14, §2 A7, §7 P-COMPENSATE; docs/conventions.md §3): when the poster
// loses (2 of 3 taker votes) the bounty is completed, the reward settles to the taker (P-SETTLE) and the whole 20 %
// hold frozen at publish is paid out (P-COMPENSATE): 10 % of the reward to the taker, 3 % to each of the three
// arbitrators (whatever they voted), the rest to the platform. All in the transaction of the closing vote.

// compensateTxn is "<platform_income credit>|<legs>" of the bounty's P-COMPENSATE txn ("" when there is none).
func (h *arbHarness) compensateTxn(bountyID string) string {
	h.t.Helper()
	return h.str(`SELECT COALESCE((SELECT COALESCE(SUM(e.amount) FILTER (WHERE a.kind = 'platform_income'), 0)::text || '|'
		|| (count(*) / 2)::text
		FROM ledger_txns t JOIN ledger_entries e ON e.txn_id = t.id JOIN ledger_accounts a ON a.id = e.account_id
		WHERE t.biz_key = 'bounty:' || $1 || ':compensate'), '')`, bountyID)
}

// TestFR_AR_5_E9_VoteTakerWins_Integration: reward 200, hold 40 (conventions §3 worked example): taker, poster, taker.
// The first taker vote is stored and moves nothing; the second closes: outcome taker, closed_by vote, compensation
// 40; taker +200 +20, each arbitrator +6 (the one who voted poster too), platform +2, the poster has nothing frozen
// left and loses reward + hold; bounty completed with hold consumed; bounty.status_changed and arbitration.closed.
func TestFR_AR_5_E9_VoteTakerWins_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200) // the poster was funded with exactly 241
	arbs := h.deciding(c, h.arbitrators(3))
	takerBefore := h.balance(c.taker, "available")

	w := h.vote(arbs[0], ids.NewULID(), c.arb, "taker", reasonTaker)
	require.Equal(t, http.StatusOK, w.Code, "the taker vote is open since FR-AR-5: %s", w.Body.String())
	assert.Equal(t, oapi.ArbitrationViewStatusDeciding, arbView(t, w).Status)
	before := h.written(c.id)
	require.Equal(t, http.StatusOK, h.vote(arbs[1], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	assert.Equal(t, before, h.written(c.id), "1:1 closes nothing and moves no money")

	w = h.vote(arbs[2], ids.NewULID(), c.arb, "taker", reasonTaker+"（第三票）")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	v := arbView(t, w)
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, v.Status)
	require.NotNil(t, v.Outcome)
	assert.Equal(t, oapi.ArbitrationViewOutcomeTaker, *v.Outcome)
	require.NotNil(t, v.ClosedBy)
	assert.Equal(t, oapi.ArbitrationViewClosedByVote, *v.ClosedBy)
	assert.Equal(t, oapi.Points(40), v.Compensation)
	assert.Equal(t, oapi.Points(40), v.CompensationHold)

	// B14: the reward and the whole hold leave the poster (the fee was consumed at publish)
	assert.Equal(t, int64(0), h.balance(c.poster, "available"))
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, takerBefore+200+20, h.balance(c.taker, "available"))
	for _, a := range arbs {
		assert.Equal(t, int64(6), h.balance(a, "available"), "every seat is paid, the poster voter's too")
	}
	assert.Equal(t, "2|5", h.compensateTxn(c.id), "platform 2; five legs: taker, three arbitrators, platform")
	assert.Equal(t, "completed|consumed", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	assert.Equal(t, "arbitrating|completed|system|arbitrated", h.str(`SELECT from_status || '|' || to_status || '|' || actor_type
		|| '|' || reason FROM bounty_events WHERE bounty_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, c.id))
	assert.Equal(t, "closed|taker|vote|40", h.str(`SELECT status || '|' || outcome || '|' || closed_by || '|' || compensation
		FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1
		AND biz_key IN ('bounty:' || $1 || ':settle', 'bounty:' || $1 || ':compensate')`, c.id), "P-SETTLE and P-COMPENSATE, once each")
	assert.Zero(t, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key IN ('bounty:' || $1 || ':refund', 'bounty:' || $1 || ':hold_release')`, c.id),
		"no refund, no release")
	assert.Equal(t, `{"ratio": null, "rounds": 3, "outcome": "taker", "bounty_id": "`+c.id+`", "closed_by": "vote", "compensation": 40, "arbitration_id": "`+c.arb+`"}`,
		h.str(`SELECT (payload->'payload')::text FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	assert.Equal(t, "arbitrating|completed", h.str(`SELECT (payload->'payload'->>'from_status') || '|' || (payload->'payload'->>'to_status')
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'bounty.status_changed' ORDER BY created_at DESC, id DESC LIMIT 1`, c.id))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_5_E9_SmallestReward_Integration: reward 10, hold 2: the taker gets 1, each arbitrator floor(10×3/100) = 0,
// the platform the remainder 1 (conventions §3). Legs of 0 points are not written; the hold is still consumed exactly.
func TestFR_AR_5_E9_SmallestReward_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(10)
	arbs := h.deciding(c, h.arbitrators(3))
	takerBefore := h.balance(c.taker, "available")
	require.Equal(t, http.StatusOK, h.vote(arbs[0], ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	require.Equal(t, http.StatusOK, h.vote(arbs[1], ids.NewULID(), c.arb, "taker", reasonTaker).Code)

	assert.Equal(t, "closed|taker|2", h.str(`SELECT status || '|' || outcome || '|' || compensation FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, takerBefore+10+1, h.balance(c.taker, "available"))
	for _, a := range arbs {
		assert.Zero(t, h.balance(a, "available"))
	}
	assert.Equal(t, "1|2", h.compensateTxn(c.id), "two legs: taker 1, platform 1")
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, "completed|consumed", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_5_ReplayedClosePostsOnce_Integration: the closing vote replayed with its Idempotency-Key returns the stored
// answer and writes nothing; B14 applied again on the completed bounty (a replayed close reaching the bounty side) is
// 409 ILLEGAL_STATE_TRANSITION and posts nothing; a new vote on the closed case is 409.
func TestFR_AR_5_ReplayedClosePostsOnce_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(150) // hold 30 = 15 + 3×4 + 3
	arbs := h.deciding(c, h.arbitrators(3))
	require.Equal(t, http.StatusOK, h.vote(arbs[0], ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	key := ids.NewULID()
	first := h.vote(arbs[1], key, c.arb, "taker", reasonTaker)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	snap := h.caseWritten(c)
	balances := func() [5]int64 {
		return [5]int64{h.balance(c.poster, "available"), h.balance(c.taker, "available"),
			h.balance(arbs[0], "available"), h.balance(arbs[1], "available"), h.balance(arbs[2], "available")}
	}
	paid := balances()
	assert.Equal(t, int64(4), paid[2])

	again := h.vote(arbs[1], key, c.arb, "taker", reasonTaker)
	assert.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	assert.JSONEq(t, first.Body.String(), again.Body.String())

	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := h.ad.Bounties.CloseArbitration(context.Background(), tx, c.id, arbitration.BountyClose{
			Outcome: arbitration.OutcomeTaker, Arbitrators: [3]string{arbs[0], arbs[1], arbs[2]},
			Pay: arbitration.CompensationConfig{PctTaker: 10, PctArbitrators: 9},
		}, h.clk.Now())
		return err
	})
	require.ErrorIs(t, err, yterr.ErrIllegalState)

	w := h.vote(arbs[2], ids.NewULID(), c.arb, "taker", reasonTaker)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, snap, h.caseWritten(c), "nothing more written")
	assert.Equal(t, paid, balances(), "nobody paid twice")
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_5_ConcurrentTakerVotes_Integration: 12 taker votes (4 per arbitrator, 12 keys) on a pool of 2 connections
// (AGENTS.md §8): exactly two are stored and close the case, ten get 409; one P-SETTLE, one P-COMPENSATE, one
// arbitration.closed; every arbitrator is paid once.
func TestFR_AR_5_ConcurrentTakerVotes_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c := h.accepted(100) // hold 20 = taker 10 + 3×3 + platform 1
	arbs := h.deciding(c, h.arbitrators(3))
	takerBefore := h.balance(c.taker, "available")

	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.vote(arbs[i%3], ids.NewULID(), c.arb, "taker", reasonTaker).Code
		}(i)
	}
	wg.Wait()
	n := map[int]int{}
	for _, code := range codes {
		n[code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 2, http.StatusConflict: 10}, n)
	assert.Equal(t, "closed|taker|20", h.str(`SELECT status || '|' || outcome || '|' || compensation FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':compensate'`, c.id))
	assert.Equal(t, takerBefore+100+10, h.balance(c.taker, "available"))
	for _, a := range arbs {
		assert.Equal(t, int64(3), h.balance(a, "available"))
	}
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_5_OutcomesKeepInvariants_Integration: one case per outcome that exists today (taker, poster) and the
// cases still open; after each, the poster's frozen balance equals reward + hold of its bounties that have not ended
// (docs/state-machines.md §7), and the global invariants hold.
func TestFR_AR_5_OutcomesKeepInvariants_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	for _, outcome := range []string{"taker", "poster"} {
		c := h.accepted(120) // hold 24
		arbs := h.deciding(c, h.arbitrators(3))
		require.Equal(t, int64(144), h.balance(c.poster, "frozen"), "reward + hold frozen while the case is open")
		for _, a := range arbs[:2] {
			require.Equal(t, http.StatusOK, h.vote(a, ids.NewULID(), c.arb, outcome, reasonTaker).Code, outcome)
		}
		assert.Equal(t, int64(0), h.balance(c.poster, "frozen"), outcome)
		want := map[string]string{"taker": "completed|consumed", "poster": "refunded|released"}[outcome]
		assert.Equal(t, want, h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id), outcome)
		requireGlobalLedgerInvariants(t, h.pool)
	}
}

// TestFR_AR_5_SplitRecorded_Integration (CI-A-024, migration 0013): B14 records the split of P-COMPENSATE in the case,
// in the closing transaction: reward 200, hold 40 → arbitrations.compensation 40, compensation_taker 20, each active
// seat's arbitration_members.compensation 6, so the platform's part is the rest, 2. The reconciliation rebuilds
// P-COMPENSATE from these rows alone: the poster, the taker and the three arbitrators reconcile clean (no
// bounty_unjudged any more), together and an arbitrator alone.
func TestFR_AR_5_SplitRecorded_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200)
	arbs := h.deciding(c, h.arbitrators(3))
	for _, a := range arbs[:2] {
		require.Equal(t, http.StatusOK, h.vote(a, ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	}
	assert.Equal(t, "40|20", h.str(`SELECT compensation || '|' || compensation_taker FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, "6,6,6", h.str(`SELECT string_agg(compensation::text, ',') FROM arbitration_members
		WHERE arbitration_id = $1 AND status = 'active'`, c.arb))
	assert.Equal(t, "2", h.str(`SELECT (a.compensation - a.compensation_taker - SUM(m.compensation))::text
		FROM arbitrations a JOIN arbitration_members m ON m.arbitration_id = a.id WHERE a.id = $1
		GROUP BY a.compensation, a.compensation_taker`, c.arb), "the platform's part, as P-COMPENSATE credited it")
	assert.Equal(t, "2|5", h.compensateTxn(c.id))

	assert.Empty(t, h.reconciledWith(c, arbs...), "B14 is modelled: no bounty_unjudged, no balance diff")
	var probs []string
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		rep, err := wreconcile.InTx(context.Background(), tx, []string{arbs[0]}, h.clk.Now())
		for _, d := range rep.Diffs {
			probs = append(probs, d.String())
		}
		return err
	}))
	assert.Empty(t, probs, "an arbitrator without a bounty of its own reconciles alone")
}

// TestFR_AR_5_WrongSplitReported_Integration (CI-A-024): a recorded split that does not match what P-COMPENSATE paid is
// reported. Each change is made by hand in a transaction that is rolled back, and the reconciliation runs inside it:
// an arbitrator's part too high shows on that arbitrator and as the poster's consumption (the platform's part
// shrinks); the taker's part too low shows on the taker and as the poster's consumption (the platform's part grows);
// parts that exceed the hold leave a negative platform part and the bounty is bounty_unjudged.
func TestFR_AR_5_WrongSplitReported_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200) // the harness funds the poster 241 without a top-up order (see reconciled)
	arbs := h.deciding(c, h.arbitrators(3))
	for _, a := range arbs[:2] {
		require.Equal(t, http.StatusOK, h.vote(a, ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	}
	require.Empty(t, h.reconciledWith(c, arbs...))
	ctx := context.Background()
	users := append([]string{c.poster, c.taker}, arbs...)
	run := func(t *testing.T, sql string, args ...any) ledger.Report {
		tx, err := h.pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, sql, args...)
		require.NoError(t, err)
		rep, err := wreconcile.InTx(ctx, tx, users, h.clk.Now())
		require.NoError(t, err)
		return rep
	}
	diffLines := func(rep ledger.Report) []string {
		out := make([]string, len(rep.Diffs))
		for i, d := range rep.Diffs {
			out[i] = d.String()
		}
		return out
	}
	gaps := func(rep ledger.Report) map[string]int64 { // actual − expected of each available-balance diff
		out := map[string]int64{}
		for _, d := range rep.Diffs {
			if d.Kind == ledger.DiffAvailable {
				out[d.Ref] = d.Actual - d.Expected
			}
		}
		return out
	}

	t.Run("an arbitrator's part too high", func(t *testing.T) {
		rep := run(t, `UPDATE arbitration_members SET compensation = 7 WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, arbs[0])
		// The platform's part shrinks to 1, so the poster's balance is unchanged and its consumption is 1 short.
		assert.Equal(t, map[string]int64{arbs[0]: -1, c.poster: 241}, gaps(rep), "%v", rep.Diffs)
		require.Len(t, rep.Diffs, 3, "%v", rep.Diffs)
		assert.True(t, hasLinePrefix(diffLines(rep), ledger.DiffConsumption+" "+c.poster+": expected 2, actual 3"), "%v", rep.Diffs)
	})
	t.Run("the taker's part too low", func(t *testing.T) {
		rep := run(t, `UPDATE arbitrations SET compensation_taker = 19 WHERE id = $1`, c.arb)
		assert.Equal(t, map[string]int64{c.taker: 1, c.poster: 241}, gaps(rep), "%v", rep.Diffs)
		require.Len(t, rep.Diffs, 3, "%v", rep.Diffs)
		assert.True(t, hasLinePrefix(diffLines(rep), ledger.DiffConsumption+" "+c.poster+": expected 4, actual 3"),
			"fee 1 + platform 3 recorded, fee 1 + platform 2 posted: %v", rep.Diffs)
	})
	t.Run("parts beyond the hold", func(t *testing.T) {
		rep := run(t, `UPDATE arbitration_members SET compensation = 10 WHERE arbitration_id = $1`, c.arb)
		var unjudged []string
		for _, d := range rep.Diffs {
			if d.Kind == wreconcile.DiffBountyUnjudged {
				unjudged = append(unjudged, d.Ref)
			}
		}
		assert.Equal(t, []string{c.id}, unjudged, "%v", rep.Diffs)
		assert.Equal(t, int64(-4), gaps(rep)[arbs[0]], "each arbitrator was paid 6, the rows say 10")
	})
}

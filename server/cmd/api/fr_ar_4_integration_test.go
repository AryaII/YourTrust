//go:build integration

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-4, E7, E8 (PRD 3.5; docs/state-machines.md §2 A3, A3d, A4, A7): each party writes one statement; the second
// opens mediation round 1. When the 48 h statement deadline passes, a party without a statement loses by default and
// the case closes at once (E7; both missing: the taker loses); when a round's deadline passes, the silent party is
// deemed to accept (E8); when the deciding period passes, the arbitrators who have not voted are replaced and the
// scan never decides. Every scan is idempotent and safe to run twice at once. E64 (kind review, R3d) comes with
// FR-RV-8 (CI-A-025 (1)).

const (
	stmtPoster = "接单人提交的材料没有给出原始出处，不符合验收标准"
	stmtTaker  = "我提交了原始出处的链接和截图，发起人的拒绝理由不成立"
)

func (h *arbHarness) state(user, key, arb, text string) *httptest.ResponseRecorder {
	return h.send(http.MethodPost, "/api/v1/arbitrations/"+arb+"/statement", user, key, mustJSON(map[string]any{"text": text}))
}

func (h *arbHarness) stated(user, arb, text string) oapi.ArbitrationView {
	h.t.Helper()
	w := h.state(user, ids.NewULID(), arb, text)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return arbView(h.t, w)
}

// awaiting is an accepted case with its three arbitrators (A2): awaiting_statements, due in 48 h.
func (h *arbHarness) awaiting(reward int64) (arbCase, []string, *arbitration.Service) {
	h.t.Helper()
	c := h.accepted(reward)
	svc := h.assigner(c.claim, h.arbitrators(3)...)
	res, err := svc.Assign(context.Background(), h.pool, c.arb)
	require.NoError(h.t, err)
	require.Len(h.t, res.ArbitratorIDs, 3, res.Skip)
	return c, res.ArbitratorIDs, svc
}

// due runs the scan rule on c's case after the clock has moved past its deadline.
func (h *arbHarness) due(svc *arbitration.Service, c arbCase) arbitration.DueResult {
	h.t.Helper()
	res, err := svc.HandleDue(context.Background(), h.pool, c.arb, svc.LoadDue(context.Background()), h.clk.Now())
	require.NoError(h.t, err)
	return res
}

func (h *arbHarness) caseRow(c arbCase) string {
	return h.str(`SELECT status || '|' || COALESCE(outcome, '-') || '|' || COALESCE(closed_by, '-') || '|' || compensation
		|| '|' || applicant_defaulted || '|' || respondent_defaulted FROM arbitrations WHERE id = $1`, c.arb)
}

// TestFR_AR_4_Statements_Integration: the poster states first: the case still awaits statements, the poster sees
// their own statement only, the taker sees none and is offered statement. The taker's statement is A3: mediating,
// round 1 at 70 % with a 48 h deadline that is also the case's due_at, arbitration.status_changed; now both read both
// statements and are offered the mediation answers; the arbitrators read both and may not answer.
func TestFR_AR_4_Statements_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.awaiting(100)

	v := arbView(t, h.getArb(c.taker, c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"statement"}, v.AllowedActions)
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"recuse"}, arbView(t, h.getArb(arbs[0], c.arb)).AllowedActions,
		"an arbitrator writes no statement; recusal only (FR-AR-6)")

	pv := h.stated(c.poster, c.arb, stmtPoster)
	assert.Equal(t, oapi.ArbitrationViewStatusAwaitingStatements, pv.Status)
	require.NotNil(t, pv.RespondentStatement)
	assert.Equal(t, stmtPoster, *pv.RespondentStatement)
	assert.Nil(t, pv.ApplicantStatement)
	assert.Empty(t, pv.AllowedActions, "the poster has stated")
	tv := arbView(t, h.getArb(c.taker, c.arb))
	assert.Nil(t, tv.RespondentStatement, "the other side's statement stays hidden until both are in")
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"statement"}, tv.AllowedActions)

	h.clk.Advance(time.Hour)
	tv = h.stated(c.taker, c.arb, stmtTaker)
	assert.Equal(t, oapi.ArbitrationViewStatusMediating, tv.Status)
	assert.Equal(t, 1, tv.Round)
	require.Len(t, tv.Rounds, 1)
	assert.Equal(t, oapi.ArbRoundRatio(70), tv.Rounds[0].Ratio)
	deadline := h.clk.Now().Add(48 * time.Hour)
	assert.True(t, tv.Rounds[0].Deadline.Equal(deadline), tv.Rounds[0].Deadline)
	require.NotNil(t, tv.DueAt)
	assert.True(t, tv.DueAt.Equal(deadline))
	require.NotNil(t, tv.ApplicantStatement)
	require.NotNil(t, tv.RespondentStatement)
	assert.Equal(t, stmtTaker, *tv.ApplicantStatement)
	assert.Equal(t, stmtPoster, *tv.RespondentStatement)
	assert.ElementsMatch(t, []oapi.ArbitrationViewAllowedActions{"mediation_accept", "mediation_reject"}, tv.AllowedActions)

	av := arbView(t, h.getArb(arbs[1], c.arb))
	require.NotNil(t, av.ApplicantStatement)
	require.NotNil(t, av.RespondentStatement)
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"recuse"}, av.AllowedActions, "no mediation answer for an arbitrator")
	assert.Equal(t, "awaiting_statements>mediating:1", h.str(`SELECT (payload->'payload'->>'from_status') || '>' ||
		(payload->'payload'->>'to_status') || ':' || (payload->'payload'->>'round') FROM outbox_events
		WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed' AND payload->'payload'->>'from_status' = 'awaiting_statements'`, c.id))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM arbitration_statements WHERE arbitration_id = $1`, c.arb))
}

// TestFR_AR_4_StatementRules_Integration: an arbitrator and a stranger → 403; unknown and malformed ids → 404; no
// login → 401; a text that is too short, too long or has control characters → 400; before A2 (accepted) → 409; a
// second statement → 409 (never edited), the same key replays; at the deadline → 409 (A3d decides; CI-A-025 (3));
// after mediation started → 409. Nothing is written by a refusal.
func TestFR_AR_4_StatementRules_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	pending := h.accepted(100)
	assert.Equal(t, http.StatusConflict, h.state(pending.taker, ids.NewULID(), pending.arb, stmtTaker).Code, "accepted: no arbitrators yet")

	c, arbs, _ := h.awaiting(100)
	count := func() int64 {
		return h.count(`SELECT count(*) FROM arbitration_statements WHERE arbitration_id = $1`, c.arb)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"arbitrator": h.state(arbs[0], ids.NewULID(), c.arb, stmtTaker),
		"stranger":   h.state(h.user(), ids.NewULID(), c.arb, stmtTaker),
	} {
		assert.Equal(t, http.StatusForbidden, w.Code, name)
	}
	assert.Equal(t, http.StatusNotFound, h.state(c.taker, ids.NewULID(), ids.NewULID(), stmtTaker).Code)
	assert.Equal(t, http.StatusNotFound, h.state(c.taker, ids.NewULID(), "not-a-ulid", stmtTaker).Code)
	assert.Equal(t, http.StatusUnauthorized, h.state("", ids.NewULID(), c.arb, stmtTaker).Code)
	for _, text := range []string{"太短", strings.Repeat("长", 2001), "包含控制字符\u0007的陈述内容"} {
		assert.Equal(t, http.StatusBadRequest, h.state(c.taker, ids.NewULID(), c.arb, text).Code)
	}
	assert.Equal(t, int64(0), count())

	key := ids.NewULID()
	first := h.state(c.taker, key, c.arb, stmtTaker)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	again := h.state(c.taker, key, c.arb, stmtTaker)
	assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	assert.JSONEq(t, first.Body.String(), again.Body.String())
	w := h.state(c.taker, ids.NewULID(), c.arb, "改主意了，重新写一份陈述内容")
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "ILLEGAL_STATE_TRANSITION")
	assert.Equal(t, int64(1), count())

	h.clk.Advance(48 * time.Hour) // exactly the deadline
	v := arbView(t, h.getArb(c.poster, c.arb))
	assert.Empty(t, v.AllowedActions, "statement is no longer offered")
	w = h.state(c.poster, ids.NewULID(), c.arb, stmtPoster)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, int64(1), count())
	assert.Equal(t, "awaiting_statements", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
}

// TestFR_AR_4_E7_PosterDefaulted_Integration: only the taker stated. At the deadline the scan closes the case for the
// taker (closed_by default, respondent_defaulted): B14 settles the reward of 200 and pays the hold of 40 as 20 to the
// taker, 6 to each of the three arbitrators although none voted (CI-019), 2 to the platform. A second run does nothing.
func TestFR_AR_4_E7_PosterDefaulted_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, svc := h.awaiting(200)
	h.stated(c.taker, c.arb, stmtTaker)
	takerBefore := h.balance(c.taker, "available")

	h.clk.Advance(48*time.Hour - time.Second)
	assert.Equal(t, arbitration.DueBusyOrMoved, h.due(svc, c).Did, "one second before the deadline: not due")
	h.clk.Advance(time.Second)
	res := h.due(svc, c)
	assert.Equal(t, arbitration.DueResult{Did: arbitration.DueClosed, Outcome: "taker"}, res)
	assert.Equal(t, "closed|taker|default|40|false|true", h.caseRow(c))
	assert.Equal(t, "completed|consumed", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	assert.Equal(t, takerBefore+200+20, h.balance(c.taker, "available"))
	for _, a := range arbs {
		assert.Equal(t, int64(6), h.balance(a, "available"))
	}
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, "20|6,6,6", h.str(`SELECT a.compensation_taker || '|' || string_agg(m.compensation::text, ',')
		FROM arbitrations a JOIN arbitration_members m ON m.arbitration_id = a.id AND m.status = 'active'
		WHERE a.id = $1 GROUP BY a.compensation_taker`, c.arb), "the split is recorded on a default close too (CI-A-024)")
	assert.Empty(t, h.reconciledWith(c, arbs...))
	assert.Equal(t, "taker|default|null|0", h.str(`SELECT (payload->'payload'->>'outcome') || '|' || (payload->'payload'->>'closed_by')
		|| '|' || COALESCE(payload->'payload'->>'ratio', 'null') || '|' || (payload->'payload'->>'rounds') FROM outbox_events
		WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))

	v := arbView(t, h.getArb(c.poster, c.arb))
	assert.True(t, v.RespondentDefaulted)
	assert.False(t, v.ApplicantDefaulted)
	snap := h.caseWritten(c)
	assert.Equal(t, arbitration.DueBusyOrMoved, h.due(svc, c).Did)
	assert.Equal(t, snap, h.caseWritten(c), "a second run writes nothing")
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_E7_TakerDefaulted_Integration: only the poster stated → outcome poster (B15): the reward and the whole
// hold go back to the poster, no compensation, applicant_defaulted.
func TestFR_AR_4_E7_TakerDefaulted_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, svc := h.awaiting(100)
	h.stated(c.poster, c.arb, stmtPoster)
	takerBefore := h.balance(c.taker, "available")
	h.clk.Advance(48 * time.Hour)
	assert.Equal(t, arbitration.DueResult{Did: arbitration.DueClosed, Outcome: "poster"}, h.due(svc, c))
	assert.Equal(t, "closed|poster|default|0|true|false", h.caseRow(c))
	assert.Equal(t, "refunded|released", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	assert.Equal(t, int64(120), h.balance(c.poster, "available"))
	assert.Equal(t, takerBefore, h.balance(c.taker, "available"))
	assert.Equal(t, int64(0), h.balance(arbs[0], "available"))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_E7_BothDefaulted_Integration: nobody stated → the applicant (the taker) loses: outcome poster, both
// flags set (CI-018).
func TestFR_AR_4_E7_BothDefaulted_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, _, svc := h.awaiting(100)
	h.clk.Advance(49 * time.Hour)
	assert.Equal(t, arbitration.DueResult{Did: arbitration.DueClosed, Outcome: "poster"}, h.due(svc, c))
	assert.Equal(t, "closed|poster|default|0|true|true", h.caseRow(c))
	assert.Equal(t, int64(120), h.balance(c.poster, "available"))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_E8_DeemedAcceptance_Integration: after both statements, the taker rejects round 1 and the poster says
// nothing. At the deadline the poster is deemed to accept: closed at 70 % (closed_by mediation, B16): reward 100 → 70
// to the taker, 30 and the hold back to the poster. A mediating case in round 2 where neither answered closes at 60 %.
func TestFR_AR_4_E8_DeemedAcceptance_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, _, svc := h.awaiting(100)
	h.stated(c.poster, c.arb, stmtPoster)
	h.stated(c.taker, c.arb, stmtTaker)
	h.respond(c.taker, c.arb, "reject")
	takerBefore := h.balance(c.taker, "available")
	h.clk.Advance(47 * time.Hour)
	assert.Equal(t, arbitration.DueBusyOrMoved, h.due(svc, c).Did)
	h.clk.Advance(time.Hour)
	assert.Equal(t, arbitration.DueResult{Did: arbitration.DueClosed, Outcome: "mediated"}, h.due(svc, c))
	assert.Equal(t, "closed|mediated|mediation|0|false|false", h.caseRow(c))
	assert.Equal(t, takerBefore+70, h.balance(c.taker, "available"))
	assert.Equal(t, int64(30+20), h.balance(c.poster, "available"))
	assert.Equal(t, "reject|-", h.str(`SELECT COALESCE(taker_resp, '-') || '|' || COALESCE(poster_resp, '-') FROM arbitration_rounds WHERE arbitration_id = $1`, c.arb))

	c2 := h.accepted(100)
	h.mediating(c2, 2)
	svc2 := h.assigner(c2.claim)
	before2 := h.balance(c2.taker, "available")
	h.clk.Advance(48 * time.Hour)
	assert.Equal(t, arbitration.DueResult{Did: arbitration.DueClosed, Outcome: "mediated"}, h.due(svc2, c2))
	_, ev := h.mediatedClose(c2)
	assert.Equal(t, "60|2|mediation", ev)
	assert.Equal(t, before2+60, h.balance(c2.taker, "available"))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_DecidingExpiry_Integration: one arbitrator voted, two did not. At the deciding deadline the scan retires
// the two silent seats (recused, permanent) and draws two new arbitrators among the eligible users (never a party or an
// earlier member), restarts due_at at now + 48 h, keeps the vote and decides nothing: the case stays deciding and no
// point moves. The new arbitrators may vote; a retired one may no longer read the case. With too few eligible users
// nothing is written.
func TestFR_AR_4_DecidingExpiry_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	pool := h.arbitrators(3)
	arbs := h.deciding(c, pool)
	require.Equal(t, http.StatusOK, h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	txns := h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, c.id)

	h.clk.Advance(48 * time.Hour)
	spare := h.arbitrators(1)
	few := h.assigner(c.claim, append(append([]string{}, pool...), spare...)...)
	snap := h.members(c.arb)
	assert.Equal(t, arbitration.DueFewReplace, h.due(few, c).Did, "one eligible user for two seats")
	assert.Equal(t, snap, h.members(c.arb), "all or nothing")

	extra := h.arbitrators(2)
	allowed := append(append(append([]string{}, pool...), spare...), extra...)
	allowed = append(allowed, c.poster, c.taker)
	h.eligible(c.poster, 90, 5)
	h.eligible(c.taker, 90, 5)
	res := h.due(h.assigner(c.claim, allowed...), c)
	require.Equal(t, arbitration.DueReplaced, res.Did)
	require.Len(t, res.Replaced, 2)
	for _, u := range res.Replaced {
		assert.NotContains(t, []string{c.poster, c.taker, arbs[0], arbs[1], arbs[2]}, u)
	}
	assert.Equal(t, "deciding", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitrations WHERE id = $1 AND due_at = $2`, c.arb, h.clk.Now().Add(48*time.Hour)))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'recused'
		AND vote IS NULL AND recuse_reason = $2`, c.arb, arbitration.RetiredReason))
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'active'`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND vote = 'poster'`, c.arb))
	assert.Equal(t, txns, h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, c.id), "the scan never decides")

	assert.Equal(t, http.StatusForbidden, h.getArb(arbs[1], c.arb).Code, "a retired arbitrator is no longer of the case")
	nv := arbView(t, h.getArb(res.Replaced[0], c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{"vote", "recuse"}, nv.AllowedActions)
	require.Equal(t, http.StatusOK, h.vote(res.Replaced[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	assert.Equal(t, "closed|poster|vote", h.str(`SELECT status || '|' || outcome || '|' || closed_by FROM arbitrations WHERE id = $1`, c.arb))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_ConcurrentStatements_Integration: 12 statements (6 per party, 12 keys) on a pool of 2 connections
// (AGENTS.md §8): exactly one per party is stored (2 × 200, 10 × 409), one round, one awaiting → mediating event.
func TestFR_AR_4_ConcurrentStatements_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c, _, _ := h.awaiting(100)
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			u, text := c.poster, stmtPoster
			if i%2 == 1 {
				u, text = c.taker, stmtTaker
			}
			codes[i] = h.state(u, ids.NewULID(), c.arb, text).Code
		}(i)
	}
	wg.Wait()
	n := map[int]int{}
	for _, code := range codes {
		n[code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 2, http.StatusConflict: 10}, n)
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM arbitration_statements WHERE arbitration_id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitration_rounds WHERE arbitration_id = $1`, c.arb))
	assert.Equal(t, "mediating|1", h.str(`SELECT status || '|' || round FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed'
		AND payload->'payload'->>'to_status' = 'mediating'`, c.id))
}

// TestFR_AR_4_TwoScannersAndParties_Integration: §0 rule 3. Two ScanDue runs at once with six late acceptances by the
// parties, all on a pool of 2 connections, on a mediating case past its deadline and on a case past its statement
// deadline: each case closes exactly once (one arbitration.closed, one P-MEDIATE, one P-REFUND); the losers write
// nothing.
func TestFR_AR_4_TwoScannersAndParties_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	med := h.accepted(100)
	h.mediating(med, 1)
	stm, _, _ := h.awaiting(100)
	dec := h.accepted(100)
	decPool := h.arbitrators(6)
	h.deciding(dec, decPool[:3])
	h.clk.Advance(48 * time.Hour)
	// One scanner service for every case: candidates scoped to this test's spare arbitrators (the dev database is shared).
	scan := h.assigner("", decPool...)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch {
			case i < 2:
				_, err := scan.ScanDue(context.Background(), h.pool, 50)
				assert.NoError(t, err)
			case i%2 == 0:
				h.mediate(med.poster, ids.NewULID(), med.arb, "accept")
			default:
				h.mediate(med.taker, ids.NewULID(), med.arb, "accept")
			}
		}(i)
	}
	wg.Wait()
	for _, c := range []arbCase{med, stm} {
		assert.Equal(t, "closed", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	}
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':mediate'`, med.id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = 'bounty:' || $1 || ':refund'`, stm.id))
	assert.Equal(t, "closed|poster|default|0|true|true", h.caseRow(stm))
	// The deciding case: replaced once, not twice (three new seats, three retired, one restart of due_at).
	assert.Equal(t, "deciding", h.str(`SELECT status FROM arbitrations WHERE id = $1`, dec.arb))
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'recused'`, dec.arb))
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'active'`, dec.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitrations WHERE id = $1 AND due_at = $2`, dec.arb, h.clk.Now().Add(48*time.Hour)))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_4_DecidingFillsMissingSeat_Integration (review finding 2): a deciding case left with two active
// arbitrators (one seat recused, as A8 will do) and a 1 : 1 vote has no silent seat; the deciding expiry still draws a
// third arbitrator, whose vote then closes the case.
func TestFR_AR_4_DecidingFillsMissingSeat_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	pool := h.arbitrators(4)
	arbs := h.deciding(c, pool[:3])
	h.exec(`UPDATE arbitration_members SET status = 'recused', recuse_reason = '测试回避' WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, arbs[2])
	require.Equal(t, http.StatusOK, h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	require.Equal(t, http.StatusOK, h.vote(arbs[1], ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	h.clk.Advance(48 * time.Hour)

	res := h.due(h.assigner(c.claim, pool...), c)
	require.Equal(t, arbitration.DueReplaced, res.Did)
	require.Len(t, res.Replaced, 1)
	assert.NotContains(t, arbs, res.Replaced[0], "an earlier member is never drawn again")
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'active'`, c.arb))
	require.Equal(t, http.StatusOK, h.vote(res.Replaced[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	assert.Equal(t, "closed|poster|vote", h.str(`SELECT status || '|' || outcome || '|' || closed_by FROM arbitrations WHERE id = $1`, c.arb))
	requireGlobalLedgerInvariants(t, h.pool)
}

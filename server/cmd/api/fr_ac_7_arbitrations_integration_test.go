//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// listMyArbitrations (GET /api/v1/arbitrations?role=arbitrator|party, CI-B-025 (1), owner brief 2026-12-28 (3)) and
// arbitration.PendingCount (UserMe.pending_arbitrations). The operation is tagged FR-AC-7 in the contract; FR-AC-7 is
// agent B's feature, so these tests carry its id and do not flip it.

func (h *arbHarness) listArbs(user, query string) *httptest.ResponseRecorder {
	return h.send(http.MethodGet, "/api/v1/arbitrations?"+query, user, "", "")
}

// arbList is listMyArbitrations for user and role (default page), with the 200 checked.
func (h *arbHarness) arbList(user, role string) oapi.ArbitrationPage {
	h.t.Helper()
	w := h.listArbs(user, "role="+role)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	arbContractOnce.Do(func() { arbContract = loadContract(h.t) })
	require.NotNil(h.t, arbContract)
	var raw any
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &raw))
	require.NoError(h.t, arbContract.doc.Components.Schemas["ArbitrationPage"].Value.VisitJSON(raw), "200 body matches the contract")
	var p oapi.ArbitrationPage
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	return p
}

// row is "id|my_role|pending|status" of one item, for compact order assertions.
func arbRows(p oapi.ArbitrationPage) []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		pending := "-"
		if it.Pending {
			pending = "pending"
		}
		out = append(out, it.Id+"|"+it.MyRole+"|"+pending+"|"+it.Status)
	}
	return out
}

func (h *arbHarness) pendingCount(user string) int64 {
	h.t.Helper()
	n, err := arbitration.PendingCount(context.Background(), h.pool, user, h.clk.Now())
	require.NoError(h.t, err)
	return n
}

// pendingRows counts the pending items of both lists of user (one page of 50 is enough for these tests).
func (h *arbHarness) pendingRows(user string) int64 { return h.pendingRowsByRole(user).Total() }

// pendingRowsByRole counts the pending items of each list of user.
func (h *arbHarness) pendingRowsByRole(user string) arbitration.Pending {
	h.t.Helper()
	var p arbitration.Pending
	for _, it := range h.arbList(user, "arbitrator").Items {
		if it.Pending {
			p.AsArbitrator++
		}
	}
	for _, it := range h.arbList(user, "party").Items {
		if it.Pending {
			p.AsParty++
		}
	}
	return p
}

func (h *arbHarness) pendingCounts(user string) arbitration.Pending {
	h.t.Helper()
	p, err := arbitration.PendingCounts(context.Background(), h.pool, user, h.clk.Now())
	require.NoError(h.t, err)
	return p
}

// TestFR_AC_7_ListMyArbitrations_Validation_Integration: role is required and must be arbitrator or party; page and
// page_size as everywhere (400 VALIDATION_FAILED, every bad field reported); a guest gets 401. A user with no case
// gets an empty page (items is [], not null).
func TestFR_AC_7_ListMyArbitrations_Validation_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	u := h.user()
	for _, q := range []string{"", "role=", "role=poster", "role=ARBITRATOR", "role=party&page=0", "role=party&page_size=51",
		"role=arbitrator&page=x"} {
		w := h.listArbs(u, q)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%q: %s", q, w.Body.String())
		assert.Contains(t, w.Body.String(), `"VALIDATION_FAILED"`, q)
	}
	w := h.listArbs(u, "role=x&page_size=0")
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"role"`)
	assert.Contains(t, w.Body.String(), `"page_size"`)
	assert.Equal(t, http.StatusUnauthorized, h.listArbs("", "role=party").Code)

	for _, role := range []string{"arbitrator", "party"} {
		w := h.listArbs(u, "role="+role)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, `{"items":[],"page":1,"page_size":20,"total":0}`, w.Body.String())
	}
	assert.Equal(t, int64(0), h.pendingCount(u))
	n, err := arbitration.PendingCount(context.Background(), h.pool, "not-a-ulid", h.clk.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)
}

// TestFR_AC_7_ListMyArbitrations_BountyParties_Integration: kind bounty. The taker (applicant) and the poster
// (respondent, found through module bounty) each see the case under role party with their own my_role, the claim's
// title, kind, bounty_id and due_at; never under role arbitrator. pending follows allowed_actions: accepted → nobody;
// awaiting_statements → both, until each has stated or the deadline has passed; mediating → each party until it
// answers the current round. PendingCount agrees with the lists at every step.
func TestFR_AC_7_ListMyArbitrations_BountyParties_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(10)
	title := h.str(`SELECT title FROM claims WHERE id = $1`, c.claim)

	p := h.arbList(c.poster, "party")
	require.Len(t, p.Items, 1)
	it := p.Items[0]
	assert.Equal(t, c.arb, it.Id)
	assert.Equal(t, "bounty", it.Kind)
	require.NotNil(t, it.BountyId)
	assert.Equal(t, c.id, *it.BountyId)
	assert.Nil(t, it.ClaimId)
	assert.Equal(t, title, it.Title)
	assert.Equal(t, "poster", it.MyRole)
	assert.Equal(t, "accepted", it.Status)
	assert.False(t, it.Pending, "accepted: nothing to do before the arbitrators are drawn")
	assert.Nil(t, it.DueAt)
	assert.Equal(t, 1, p.Total)
	assert.Equal(t, []string{c.arb + "|taker|-|accepted"}, arbRows(h.arbList(c.taker, "party")))
	assert.Empty(t, h.arbList(c.poster, "arbitrator").Items)
	assert.Empty(t, h.arbList(c.taker, "arbitrator").Items)

	// A2: awaiting_statements, both owe a statement.
	res, err := h.assigner(c.claim, h.arbitrators(3)...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	arbs := res.ArbitratorIDs
	require.Len(t, arbs, 3, res.Skip)
	pp := h.arbList(c.poster, "party").Items[0]
	assert.True(t, pp.Pending)
	require.NotNil(t, pp.DueAt)
	assert.True(t, pp.DueAt.Equal(h.clk.Now().Add(48*time.Hour)))
	assert.True(t, h.arbList(c.taker, "party").Items[0].Pending)
	assert.Equal(t, int64(1), h.pendingCount(c.poster))
	assert.Equal(t, int64(1), h.pendingCount(c.taker))
	for _, a := range arbs {
		assert.Equal(t, []string{c.arb + "|arbitrator|-|awaiting_statements"}, arbRows(h.arbList(a, "arbitrator")))
		assert.Equal(t, int64(0), h.pendingCount(a), "an arbitrator has nothing to vote on before deciding")
	}

	h.stated(c.poster, c.arb, stmtPoster)
	assert.False(t, h.arbList(c.poster, "party").Items[0].Pending, "the poster has stated")
	assert.True(t, h.arbList(c.taker, "party").Items[0].Pending, "the taker still owes a statement")
	assert.Equal(t, int64(0), h.pendingCount(c.poster))
	assert.Equal(t, int64(1), h.pendingCount(c.taker))

	h.clk.Advance(48 * time.Hour) // at the deadline the statement is no longer accepted (State: before due_at)
	assert.False(t, h.arbList(c.taker, "party").Items[0].Pending, "the deadline has passed: nothing the taker can do")
	assert.Equal(t, int64(0), h.pendingCount(c.taker))
}

// TestFR_AC_7_ListMyArbitrations_Mediation_Integration: mediating, the current round open: both parties are pending
// until each answers it (accept or reject); an earlier round's answers do not count.
func TestFR_AC_7_ListMyArbitrations_Mediation_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(10)
	h.mediating(c, 2)
	assert.True(t, h.arbList(c.poster, "party").Items[0].Pending)
	assert.True(t, h.arbList(c.taker, "party").Items[0].Pending)

	v := h.respond(c.poster, c.arb, "reject") // an accept would close the case at once (A4)
	require.Equal(t, oapi.ArbitrationViewStatusMediating, v.Status)
	assert.False(t, h.arbList(c.poster, "party").Items[0].Pending, "the poster answered round 2")
	assert.True(t, h.arbList(c.taker, "party").Items[0].Pending, "the taker has not")
	assert.Equal(t, int64(0), h.pendingCount(c.poster))
	assert.Equal(t, int64(1), h.pendingCount(c.taker))
	assert.Equal(t, h.pendingRows(c.taker), h.pendingCount(c.taker))
}

// TestFR_AC_7_ListMyArbitrations_ArbitratorOrder_Integration: role arbitrator. Pending first (an active member who has
// not voted while the case is deciding), then newest first; paging keeps that order and total counts every case. A
// vote clears pending; a recused member still sees the row (pending false) but getArbitration refuses it (A8).
func TestFR_AC_7_ListMyArbitrations_ArbitratorOrder_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	arbs := h.arbitrators(3)
	older := h.accepted(10)
	h.deciding(older, arbs)
	h.clk.Advance(time.Minute)
	newer := h.accepted(10)
	_, err := h.assigner(newer.claim, arbs...).Assign(context.Background(), h.pool, newer.arb)
	require.NoError(t, err)

	a := arbs[0]
	assert.Equal(t, []string{older.arb + "|arbitrator|pending|deciding", newer.arb + "|arbitrator|-|awaiting_statements"},
		arbRows(h.arbList(a, "arbitrator")), "pending first, although older")
	assert.Equal(t, int64(1), h.pendingCount(a))
	assert.Empty(t, h.arbList(a, "party").Items)

	w := h.listArbs(a, "role=arbitrator&page=2&page_size=1")
	require.Equal(t, http.StatusOK, w.Code)
	var p oapi.ArbitrationPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	assert.Equal(t, []string{newer.arb + "|arbitrator|-|awaiting_statements"}, arbRows(p))
	assert.Equal(t, 2, p.Page)
	assert.Equal(t, 1, p.PageSize)
	assert.Equal(t, 2, p.Total)

	vw := h.vote(a, ids.NewULID(), older.arb, "taker", "接单人的材料符合验收标准，拒绝理由不成立。")
	require.Equal(t, http.StatusOK, vw.Code, vw.Body.String())
	assert.Equal(t, []string{newer.arb + "|arbitrator|-|awaiting_statements", older.arb + "|arbitrator|-|deciding"},
		arbRows(h.arbList(a, "arbitrator")), "after the vote: newest first")
	assert.Equal(t, int64(0), h.pendingCount(a))
	assert.True(t, h.arbList(arbs[1], "arbitrator").Items[0].Pending, "the others have not voted")

	h.exec(`UPDATE arbitration_members SET status = 'recused', recuse_reason = 'test' WHERE arbitration_id = $1
		AND arbitrator_id = $2`, older.arb, arbs[2])
	rows := arbRows(h.arbList(arbs[2], "arbitrator"))
	assert.Equal(t, []string{newer.arb + "|arbitrator|-|awaiting_statements", older.arb + "|arbitrator|-|deciding"}, rows,
		"a recused member sees the row, not pending")
	assert.Equal(t, http.StatusForbidden, h.getArb(arbs[2], older.arb).Code, "but not the case")
	assert.Equal(t, int64(0), h.pendingCount(arbs[2]))
}

// TestFR_AC_7_ListMyArbitrations_Review_Integration: kind review. The dissenter sees the case under role party as
// dissenter, with claim_id and the claim's title and no bounty_id; pending while the statement is owed. After the
// statement the case is deciding: the dissenter is no longer pending, the three arbitrators are.
func TestFR_AC_7_ListMyArbitrations_Review_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.reviewAwaiting("refuted")
	p := h.arbList(c.dissenter, "party")
	require.Len(t, p.Items, 1)
	it := p.Items[0]
	assert.Equal(t, "review", it.Kind)
	assert.Equal(t, "dissenter", it.MyRole)
	assert.Nil(t, it.BountyId)
	require.NotNil(t, it.ClaimId)
	assert.Equal(t, c.claim, *it.ClaimId)
	assert.Equal(t, h.str(`SELECT title FROM claims WHERE id = $1`, c.claim), it.Title)
	assert.True(t, it.Pending)
	assert.Equal(t, int64(1), h.pendingCount(c.dissenter))
	assert.Empty(t, h.arbList(c.reviewers[0], "party").Items, "the other reviewers are not parties")

	h.step("/api/v1/arbitrations/"+c.arb+"/statement", c.dissenter, `{"text":"我投的是少数意见，理由如下：证据二的来源不可靠。"}`, http.StatusOK)
	assert.False(t, h.arbList(c.dissenter, "party").Items[0].Pending)
	assert.Equal(t, int64(0), h.pendingCount(c.dissenter))
	for _, a := range arbs {
		assert.Equal(t, []string{c.arb + "|arbitrator|pending|deciding"}, arbRows(h.arbList(a, "arbitrator")))
		assert.Equal(t, int64(1), h.pendingCount(a))
	}
}

// TestFR_AC_7_ListMyArbitrations_PendingCount_Integration: PendingCounts (the SQL of UserMe.pending_as_arbitrator
// and pending_as_party, CI-C-017 (5)) counts exactly the pending rows of each list, for a user who is a party of one
// case and an arbitrator of another (counted once in each role); the old PendingCount is their sum
// (pending_arbitrations). Both run on a caller's transaction as well as on the pool.
func TestFR_AC_7_ListMyArbitrations_PendingCount_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	arbs := h.arbitrators(3)
	judged := h.accepted(10)
	h.deciding(judged, arbs)
	// arbs[0] publishes a bounty that goes to arbitration: a party (poster) of that case, mediating round 1.
	own := h.acceptedBy(arbs[0], 10)
	h.mediating(own, 1)

	u := arbs[0]
	assert.Equal(t, arbitration.Pending{AsArbitrator: 1, AsParty: 1}, h.pendingCounts(u))
	assert.Equal(t, int64(2), h.pendingCount(u))
	assert.Equal(t, h.pendingRowsByRole(u), h.pendingCounts(u))
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		p, err := arbitration.PendingCounts(context.Background(), tx, u, h.clk.Now())
		assert.Equal(t, arbitration.Pending{AsArbitrator: 1, AsParty: 1}, p)
		if err != nil {
			return err
		}
		n, err := arbitration.PendingCount(context.Background(), tx, u, h.clk.Now())
		assert.Equal(t, int64(2), n)
		return err
	}))
	for _, x := range []string{own.taker, own.poster, judged.taker, judged.poster, arbs[1]} {
		assert.Equal(t, h.pendingRowsByRole(x), h.pendingCounts(x), x)
		assert.Equal(t, h.pendingCounts(x).Total(), h.pendingCount(x), x)
	}
	assert.Equal(t, arbitration.Pending{AsArbitrator: 1}, h.pendingCounts(arbs[1]))
	assert.Equal(t, arbitration.Pending{AsParty: 1}, h.pendingCounts(own.taker), "the taker owes an answer to round 1")
	p, err := arbitration.PendingCounts(context.Background(), h.pool, "not-a-ulid", h.clk.Now())
	require.NoError(t, err)
	assert.Equal(t, arbitration.Pending{}, p)
}

// TestFR_AC_7_ListMyArbitrations_SmallPool_Integration: a pool of 2 connections and 12 concurrent lists: every one is
// 200 (the read never takes a second connection while its transaction is open, AGENTS.md §8).
func TestFR_AC_7_ListMyArbitrations_SmallPool_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c := h.accepted(10)
	var wg sync.WaitGroup
	codes := make([]int, 12)
	start := time.Now()
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			user, role := c.poster, "party"
			if i%2 == 1 {
				user = c.taker
			}
			codes[i] = h.listArbs(user, "role="+role).Code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		assert.Equal(t, http.StatusOK, code, i)
	}
	assert.Less(t, time.Since(start), 10*time.Second)
}

// TestFR_AC_7_ListMyArbitrations_PastDeadline_Integration: deadlines the scans have not acted on yet. A mediation round
// past its deadline still offers accept (Mediate takes it), so a party that has not answered stays pending; a deciding
// case past due_at still takes votes, so an arbitrator who has not voted stays pending. Once the case is closed
// nobody is pending. The count agrees with the lists at each step.
func TestFR_AC_7_ListMyArbitrations_PastDeadline_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	med := h.accepted(10)
	h.mediating(med, 1)
	arbs := h.arbitrators(3)
	dec := h.accepted(10)
	h.deciding(dec, arbs)

	h.clk.Advance(48*time.Hour + time.Minute)
	for _, u := range []string{med.poster, med.taker} {
		assert.True(t, h.arbList(u, "party").Items[0].Pending, "round over, accept still offered")
		assert.Equal(t, int64(1), h.pendingCount(u))
	}
	g := arbView(t, h.getArb(med.poster, med.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsMediationAccept}, g.AllowedActions,
		"the list agrees with allowed_actions")
	for _, a := range arbs {
		assert.True(t, h.arbList(a, "arbitrator").Items[0].Pending, "deciding past due_at still takes votes")
		assert.Equal(t, h.pendingRows(a), h.pendingCount(a))
	}

	for _, a := range arbs[:2] { // two votes for the same side close the case (A7)
		w := h.vote(a, ids.NewULID(), dec.arb, "poster", "发起人的拒绝理由成立，材料没有给出原始出处。")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	require.Equal(t, "closed", h.str(`SELECT status FROM arbitrations WHERE id = $1`, dec.arb))
	for _, a := range arbs {
		assert.Equal(t, []string{dec.arb + "|arbitrator|-|closed"}, arbRows(h.arbList(a, "arbitrator")), "closed: nobody pending")
		assert.Equal(t, int64(0), h.pendingCount(a))
	}
	for _, u := range []string{dec.poster, dec.taker} {
		assert.False(t, h.arbList(u, "party").Items[0].Pending)
		assert.Equal(t, int64(0), h.pendingCount(u))
	}
}

// TestFR_AC_7_ListMyArbitrations_PartyOrder_Integration: role party with several cases of one poster: pending first
// although older, then newest first; paging keeps the order and total counts every case. The cases where the user is
// the taker and those where it is the poster are listed together.
func TestFR_AC_7_ListMyArbitrations_PartyOrder_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	older := h.accepted(10)
	_, err := h.assigner(older.claim, h.arbitrators(3)...).Assign(context.Background(), h.pool, older.arb) // awaiting: pending
	require.NoError(t, err)
	h.clk.Advance(time.Minute)
	newer := h.acceptedBy(older.poster, 10) // accepted: not pending
	h.clk.Advance(time.Minute)
	taken := h.accepted(10) // the same user as the taker of a third case, accepted: not pending
	h.exec(`UPDATE bounties SET taker_id = $2 WHERE id = $1`, taken.id, older.poster)
	h.exec(`UPDATE arbitrations SET requested_by = $2 WHERE id = $1`, taken.arb, older.poster)

	u := older.poster
	assert.Equal(t, []string{older.arb + "|poster|pending|awaiting_statements", taken.arb + "|taker|-|accepted",
		newer.arb + "|poster|-|accepted"}, arbRows(h.arbList(u, "party")))
	w := h.listArbs(u, "role=party&page=2&page_size=2")
	require.Equal(t, http.StatusOK, w.Code)
	var p oapi.ArbitrationPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	assert.Equal(t, []string{newer.arb + "|poster|-|accepted"}, arbRows(p))
	assert.Equal(t, 3, p.Total)
	assert.Equal(t, int64(1), h.pendingCount(u))
	assert.Equal(t, h.pendingRows(u), h.pendingCount(u))
}

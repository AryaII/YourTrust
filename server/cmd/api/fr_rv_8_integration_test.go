//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-RV-8 (PRD 3.3; docs/state-machines.md §2.1 R1–R5, §3 C7–C9): the lone reviewer of a 2:1 panel (supported vs
// refuted, either direction) takes the verdict to arbitration once, within dissent_until, while the claim is
// provisional (E63); the observation pauses (C7); three arbitrators are drawn without the panel and the claim's creator
// (R3); only the dissenter states (R3a), or loses by default after 48 h (R3d, E64); 2 of 3 votes uphold (R5: the
// verdict becomes the dissenter's vote) or dismiss (R4: the verdict stays); both restart the observation. No points
// move. The claim side is module B's review.ArbitrationSide, mounted as in production (withArbitration).

const rvObservation = 48 * time.Hour

// dissent is a fixture: a provisional claim whose newest closed panel ended 2:1 with a dissenter (R1).
type dissent struct {
	claim, panel, creator, dissenter string
	reviewers                        []string // all three, ascending
	decision, verdict                string   // the dissenter's vote; the claim's verdict (the opposite pole)
}

func rvOpposite(v string) string {
	if v == "supported" {
		return "refuted"
	}
	return "supported"
}

// dissentClaim writes the claim (provisional, verdict the opposite of decision, due now + 48 h), its closed round-1
// panel with three cast votes, and R1's fields for the middle reviewer (dissent_until = now + 24 h).
func (h *arbHarness) dissentClaim(decision string) dissent {
	h.t.Helper()
	now := h.clk.Now()
	d := dissent{creator: h.user(), panel: ids.NewULID(), decision: decision, verdict: rvOpposite(decision)}
	d.claim = testenv.NewClaim(h.t, h.pool, d.creator, false).ID
	h.exec(`UPDATE claims SET verdict_state = 'provisional', verdict = $2, due_at = $3 WHERE id = $1`,
		d.claim, d.verdict, now.Add(rvObservation))
	for range 3 {
		d.reviewers = append(d.reviewers, h.user())
	}
	sort.Strings(d.reviewers)
	d.dissenter = d.reviewers[1]
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, due_at, dissent_reviewer_id, dissent_decision,
		dissent_until, created_at, updated_at) VALUES ($1, $2, 'closed', 1, $3, $4, $5, $6, $7, $7)`,
		d.panel, d.claim, now.Add(24*time.Hour), d.dissenter, decision, now.Add(24*time.Hour), now.Add(-time.Hour))
	for _, r := range d.reviewers {
		v := d.verdict
		if r == d.dissenter {
			v = decision
		}
		h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', $4, '固定数据的署名理由，十个字以上', $5)`, ids.NewULID(), d.panel, r, v, now.Add(-time.Minute))
	}
	return d
}

func (h *arbHarness) requestReview(user, key, claimID string) *httptest.ResponseRecorder {
	return h.send(http.MethodPost, "/api/v1/claims/"+claimID+"/review-arbitration", user, key, "")
}

// claimState is "verdict_state|verdict|due_at (RFC 3339 UTC or null)".
func (h *arbHarness) claimState(claimID string) string {
	h.t.Helper()
	var state, verdict string
	var due *time.Time
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT verdict_state, COALESCE(verdict, '-'), due_at
		FROM claims WHERE id = $1`, claimID).Scan(&state, &verdict, &due))
	ds := "null"
	if due != nil {
		ds = due.UTC().Format(time.RFC3339)
	}
	return state + "|" + verdict + "|" + ds
}

// reviewCase is a kind=review case taken through R2 by the dissenter.
type reviewCase struct {
	dissent
	arb string
}

func (h *arbHarness) reviewAccepted(decision string) reviewCase {
	h.t.Helper()
	d := h.dissentClaim(decision)
	w := h.requestReview(d.dissenter, ids.NewULID(), d.claim)
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return reviewCase{dissent: d, arb: arbView(h.t, w).Id}
}

// reviewAwaiting draws three new eligible arbitrators for an accepted case (R3).
func (h *arbHarness) reviewAwaiting(decision string) (reviewCase, []string, *arbitration.Service) {
	h.t.Helper()
	c := h.reviewAccepted(decision)
	allow := h.arbitrators(3)
	svc := h.assigner(c.claim, allow...)
	res, err := svc.Assign(context.Background(), h.pool, c.arb)
	require.NoError(h.t, err)
	require.Equal(h.t, allow, res.ArbitratorIDs, res.Skip)
	return c, allow, svc
}

// reviewDeciding: R3 then R3a (the dissenter's statement through the endpoint).
func (h *arbHarness) reviewDeciding(decision string) (reviewCase, []string, *arbitration.Service) {
	h.t.Helper()
	c, arbs, svc := h.reviewAwaiting(decision)
	h.step("/api/v1/arbitrations/"+c.arb+"/statement", c.dissenter, `{"text":"我投的是少数意见，理由如下：证据二的来源不可靠。"}`, http.StatusOK)
	return c, arbs, svc
}

// rvEvent returns the payload (the envelope's payload object) of the only event of type on the claim's aggregate.
func (h *arbHarness) rvEvents(claimID, typ string) []map[string]any {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT topic, partition_key, aggregate_type, payload->'payload'
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2 ORDER BY created_at, id`, claimID, typ)
	require.NoError(h.t, err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var topic, key, agg string
		var raw []byte
		require.NoError(h.t, rows.Scan(&topic, &key, &agg, &raw))
		assert.Equal(h.t, "claim.events", topic, typ)
		assert.Equal(h.t, claimID, key, typ)
		assert.Equal(h.t, "claim", agg, typ)
		var p map[string]any
		require.NoError(h.t, json.Unmarshal(raw, &p))
		out = append(out, p)
	}
	require.NoError(h.t, rows.Err())
	return out
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ledgerRows counts the ledger entries of users: kind review never moves points.
func (h *arbHarness) ledgerRows(users ...string) int64 {
	return h.count(`SELECT count(*) FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
		WHERE a.owner_type = 'user' AND a.owner_id = ANY($1::bpchar[])`, users)
}

// TestFR_RV_8_Request_Integration: R2 by the dissenter, both directions (CI-020). One transaction: the case (kind
// review, accepted, panel, requested_by), C7 (claims.due_at = NULL, verdict unchanged) and review.arbitration_opened;
// 201 with the dissenter's view (dissent_decision = his own vote). The same key replays; getArbitration serves the
// dissenter and nobody else before arbitrators are drawn. No points.
func TestFR_RV_8_Request_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	for _, decision := range []string{"refuted", "supported"} { // 2 supported : 1 refuted, and the mirror
		d := h.dissentClaim(decision)
		key := ids.NewULID()
		w := h.requestReview(d.dissenter, key, d.claim)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		v := arbView(t, w)
		assert.Equal(t, oapi.ArbitrationViewKindReview, v.Kind)
		assert.Equal(t, oapi.ArbitrationViewStatusAccepted, v.Status)
		assert.Equal(t, oapi.ArbitrationViewMyRoleDissenter, v.MyRole)
		require.NotNil(t, v.ClaimId)
		assert.Equal(t, d.claim, *v.ClaimId)
		assert.Nil(t, v.BountyId)
		require.NotNil(t, v.DissentDecision)
		assert.Equal(t, decision, string(*v.DissentDecision))
		assert.Equal(t, 0, v.Round)
		assert.Zero(t, v.CompensationHold)
		assert.Empty(t, v.Members)
		assert.Empty(t, v.AllowedActions, "no statement before arbitrators are drawn")

		assert.Equal(t, "review|accepted|"+d.panel+"|"+d.dissenter, h.str(`SELECT kind || '|' || status || '|' || panel_id
			|| '|' || requested_by FROM arbitrations WHERE claim_id = $1`, d.claim))
		assert.Equal(t, "provisional|"+d.verdict+"|null", h.claimState(d.claim), "C7: observation paused, verdict kept")
		ev := h.rvEvents(d.claim, arbitration.EventReviewOpened)
		require.Len(t, ev, 1)
		assert.Equal(t, []string{"arbitration_id", "claim_id", "panel_id"}, keysOf(ev[0]))
		assert.Equal(t, v.Id, ev[0]["arbitration_id"])
		assert.Equal(t, d.panel, ev[0]["panel_id"])

		again := h.requestReview(d.dissenter, key, d.claim)
		require.Equal(t, http.StatusCreated, again.Code)
		assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
		assert.Equal(t, norm(w.Body.Bytes()), norm(again.Body.Bytes()), "replay: same answer")
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitrations WHERE claim_id = $1`, d.claim))
		assert.Len(t, h.rvEvents(d.claim, arbitration.EventReviewOpened), 1, "the replay writes nothing")

		g := h.getArb(d.dissenter, v.Id)
		require.Equal(t, http.StatusOK, g.Code, g.Body.String())
		assert.Equal(t, decision, string(*arbView(t, g).DissentDecision))
		for _, other := range []string{d.reviewers[0], d.reviewers[2], d.creator, h.user()} {
			assert.Equal(t, http.StatusForbidden, h.getArb(other, v.Id).Code, "only the dissenter and the arbitrators read the case")
		}
		assert.Zero(t, h.ledgerRows(append([]string{d.creator}, d.reviewers...)...), "no points")
	}
}

// TestFR_RV_8_E63_Refusals_Integration: every refusal of R2 answers as the contract says and writes nothing: not the
// dissenter (another reviewer, the creator, a stranger) 403; a panel without a dissenter 403; a claim without a closed
// panel 403; an unknown or malformed claim 404; a guest 401; after dissent_until, or a claim that is no longer
// provisional, 409 DISSENT_WINDOW_CLOSED (at dissent_until exactly it is still accepted); a newer closed panel without
// a dissenter makes the old dissenter a non-dissenter (403: R2 judges the claim's newest closed panel); a second
// request (new key) 409 ARBITRATION_ALREADY_REQUESTED, also after the case closed.
func TestFR_RV_8_E63_Refusals_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	nothing := func(d dissent, state string) {
		t.Helper()
		assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM arbitrations WHERE claim_id = $1`, d.claim))
		assert.Equal(t, state, h.claimState(d.claim), "claim untouched")
		assert.Empty(t, h.rvEvents(d.claim, arbitration.EventReviewOpened))
	}
	refuse := func(user, claimID string, status int, code oapi.ErrorCode) {
		t.Helper()
		w := h.requestReview(user, ids.NewULID(), claimID)
		require.Equal(t, status, w.Code, w.Body.String())
		assert.Equal(t, string(code), errCodeOf(w.Body.String()))
		if code == oapi.FORBIDDEN || code == oapi.DISSENTWINDOWCLOSED {
			assert.Contains(t, w.Body.String(), "已过申请期或无申请资格", "E63 prompt")
		}
	}

	d := h.dissentClaim("refuted")
	state := h.claimState(d.claim)
	for _, u := range []string{d.reviewers[0], d.reviewers[2], d.creator, h.user()} {
		refuse(u, d.claim, http.StatusForbidden, oapi.FORBIDDEN)
	}
	assert.Equal(t, http.StatusUnauthorized, h.requestReview("", ids.NewULID(), d.claim).Code)
	refuse(d.dissenter, ids.NewULID(), http.StatusNotFound, oapi.NOTFOUND)
	refuse(d.dissenter, "not-a-ulid", http.StatusNotFound, oapi.NOTFOUND)
	nothing(d, state)

	// a third vote of insufficient makes no dissenter (R1)
	nd := h.dissentClaim("refuted")
	h.exec(`UPDATE review_panels SET dissent_reviewer_id = NULL, dissent_decision = NULL, dissent_until = NULL WHERE id = $1`, nd.panel)
	refuse(nd.dissenter, nd.claim, http.StatusForbidden, oapi.FORBIDDEN)

	// a claim without any closed panel
	bare := testenv.NewClaim(t, h.pool, h.user(), false).ID
	refuse(d.dissenter, bare, http.StatusForbidden, oapi.FORBIDDEN)

	// the window: now = dissent_until is still in time (R2 "now ≤ dissent_until"); one second later it is closed
	late := h.dissentClaim("supported")
	lateState := h.claimState(late.claim)
	h.clk.Advance(24*time.Hour + time.Second)
	refuse(late.dissenter, late.claim, http.StatusConflict, oapi.DISSENTWINDOWCLOSED)
	nothing(late, lateState)
	edge := h.dissentClaim("supported")
	h.exec(`UPDATE review_panels SET dissent_until = $2 WHERE id = $1`, edge.panel, h.clk.Now())
	require.Equal(t, http.StatusCreated, h.requestReview(edge.dissenter, ids.NewULID(), edge.claim).Code, "at dissent_until")

	// the claim is no longer provisional
	fin := h.dissentClaim("refuted")
	h.exec(`UPDATE claims SET verdict_state = 'final' WHERE id = $1`, fin.claim)
	finState := h.claimState(fin.claim)
	refuse(fin.dissenter, fin.claim, http.StatusConflict, oapi.DISSENTWINDOWCLOSED)
	nothing(fin, finState)

	// a newer panel closed since (round 2, no dissent): the dissenter's panel is no longer the latest
	newer := h.dissentClaim("refuted")
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round) VALUES ($1, $2, 'closed', 2)`, ids.NewULID(), newer.claim)
	newerState := h.claimState(newer.claim)
	refuse(newer.dissenter, newer.claim, http.StatusForbidden, oapi.FORBIDDEN)
	nothing(newer, newerState)

	// once per panel: a second request with a new key, also once the case has closed
	once := h.reviewAccepted("refuted")
	refuse(once.dissenter, once.claim, http.StatusConflict, oapi.ARBITRATIONALREADYREQUESTED)
	h.exec(`UPDATE arbitrations SET status = 'closed', outcome = 'dismissed', closed_by = 'default' WHERE id = $1`, once.arb)
	refuse(once.dissenter, once.claim, http.StatusConflict, oapi.ARBITRATIONALREADYREQUESTED)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitrations WHERE panel_id = $1`, once.panel))
}

// TestFR_RV_8_E63_ConcurrentRequests_Integration: 12 requests by the dissenter with 12 keys at once on a pool of 2
// connections (AGENTS.md §8): exactly one 201, eleven 409 ARBITRATION_ALREADY_REQUESTED, one case, one event, and the
// observation paused once.
func TestFR_RV_8_E63_ConcurrentRequests_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	d := h.dissentClaim("refuted")
	codes := make([]int, 12)
	bodies := make([]string, 12)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.requestReview(d.dissenter, ids.NewULID(), d.claim)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait()
	created := 0
	for i, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			assert.Equal(t, string(oapi.ARBITRATIONALREADYREQUESTED), errCodeOf(bodies[i]))
		default:
			t.Errorf("unexpected %d: %s", c, bodies[i])
		}
	}
	assert.Equal(t, 1, created)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitrations WHERE claim_id = $1`, d.claim))
	assert.Len(t, h.rvEvents(d.claim, arbitration.EventReviewOpened), 1)
	assert.Equal(t, "provisional|"+d.verdict+"|null", h.claimState(d.claim))
}

// TestFR_RV_8_Assign_Integration: R3. The three panel reviewers (the dissenter among them) and the claim's creator are
// eligible arbitrators in the claim's domain and are still never drawn; three other eligible users are. Fewer than
// three after the exclusions → the case stays accepted. The draw writes review.arbitration_status_changed with the
// three arbitrator ids (CI-A-027 (2)) and due_at = now + 48 h; the dissenter is then offered the statement.
func TestFR_RV_8_Assign_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.reviewAccepted("refuted")
	excluded := append([]string{c.creator}, c.reviewers...)
	for _, u := range excluded {
		h.eligible(u, 95, 6)
	}
	two := h.arbitrators(2)
	svc := h.assigner(c.claim, append(append([]string{}, excluded...), two...)...)
	res, err := svc.Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	assert.Empty(t, res.ArbitratorIDs)
	assert.Equal(t, arbitration.SkipFewArbitrators, res.Skip)
	assert.Equal(t, 2, res.Candidates, "the panel and the creator are excluded")
	assert.Equal(t, "accepted", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))

	third := h.arbitrators(1)
	allow := append(append(append([]string{}, excluded...), two...), third...)
	res, err = h.assigner(c.claim, allow...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	want := append(append([]string{}, two...), third...)
	sort.Strings(want)
	assert.Equal(t, want, res.ArbitratorIDs)
	assert.Equal(t, "awaiting_statements", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	var due time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT due_at FROM arbitrations WHERE id = $1`, c.arb).Scan(&due))
	assert.True(t, due.Equal(h.clk.Now().Add(48*time.Hour)), due)
	ev := h.rvEvents(c.claim, arbitration.EventReviewStatusChanged)
	require.Len(t, ev, 1)
	assert.Equal(t, []string{"arbitration_id", "arbitrator_ids", "claim_id", "from_status", "to_status"}, keysOf(ev[0]))
	gotIDs := []string{}
	for _, id := range ev[0]["arbitrator_ids"].([]any) {
		gotIDs = append(gotIDs, id.(string))
	}
	assert.Equal(t, want, gotIDs, "arbitrator_ids: the three drawn, so the notification consumer knows whom to tell (CI-A-027 (2))")
	assert.Equal(t, "accepted", ev[0]["from_status"])
	assert.Equal(t, "awaiting_statements", ev[0]["to_status"])

	g := arbView(t, h.getArb(c.dissenter, c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsStatement}, g.AllowedActions)
	ga := arbView(t, h.getArb(want[0], c.arb))
	assert.Equal(t, oapi.ArbitrationViewMyRoleArbitrator, ga.MyRole)
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsRecuse}, ga.AllowedActions)
	assert.Equal(t, http.StatusForbidden, h.getArb(c.reviewers[0], c.arb).Code)
}

// TestFR_RV_8_Statement_Integration: R3a. Only the dissenter states (an arbitrator 403, the other reviewers 403); the
// statement moves the case to deciding with due_at = now + 48 h and review.arbitration_status_changed; a second
// statement is 409; the arbitrators then see the statement and may vote. Mediation never applies to kind review (409).
func TestFR_RV_8_Statement_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.reviewAwaiting("supported")
	path := "/api/v1/arbitrations/" + c.arb + "/statement"
	body := `{"text":"我投的是少数意见，理由如下：证据二的来源不可靠。"}`
	h.step(path, arbs[0], body, http.StatusForbidden)
	h.step(path, c.reviewers[0], body, http.StatusForbidden)
	h.step(path, c.dissenter, `{"text":"太短"}`, http.StatusBadRequest)

	w := h.send(http.MethodPost, path, c.dissenter, ids.NewULID(), body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	v := arbView(t, w)
	assert.Equal(t, oapi.ArbitrationViewStatusDeciding, v.Status)
	require.NotNil(t, v.ApplicantStatement)
	assert.Nil(t, v.RespondentStatement)
	require.NotNil(t, v.DueAt)
	assert.True(t, v.DueAt.Equal(h.clk.Now().Add(48*time.Hour)), v.DueAt)
	ev := h.rvEvents(c.claim, arbitration.EventReviewStatusChanged)
	require.Len(t, ev, 2)
	assert.Equal(t, "awaiting_statements", ev[1]["from_status"])
	assert.Equal(t, "deciding", ev[1]["to_status"])
	assert.NotContains(t, ev[1], "arbitrator_ids", "arbitrator_ids only when to_status=awaiting_statements (CI-A-027 (2))")

	h.step(path, c.dissenter, body, http.StatusConflict)
	va := arbView(t, h.getArb(arbs[1], c.arb))
	require.NotNil(t, va.ApplicantStatement)
	assert.ElementsMatch(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsVote,
		oapi.ArbitrationViewAllowedActionsRecuse}, va.AllowedActions)
	h.step("/api/v1/arbitrations/"+c.arb+"/mediation", c.dissenter, `{"response":"accept"}`, http.StatusConflict)
	assert.Equal(t, "deciding|0", h.str(`SELECT status || '|' || round FROM arbitrations WHERE id = $1`, c.arb))
}

// TestFR_RV_8_UpheldFlipsVerdict_Integration: R3v + R5 in both directions. The first uphold vote does not close;
// the second does (closed, upheld, vote): the claim's verdict becomes the dissenter's vote, stays provisional, and
// the observation restarts at now + 48 h (C9, claim.status_changed by module B); review.arbitration_closed carries the
// new verdict; votes and signed reasons are public to the readers of the case once closed. A vote of the bounty kind
// is 422. No points.
func TestFR_RV_8_UpheldFlipsVerdict_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	for _, decision := range []string{"refuted", "supported"} {
		c, arbs, _ := h.reviewDeciding(decision)
		w := h.vote(arbs[0], ids.NewULID(), c.arb, "taker", "这是一条足够长的裁决理由。")
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())

		w = h.vote(arbs[0], ids.NewULID(), c.arb, "uphold", "异议成立：证据二的来源确实不可靠。")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		v := arbView(t, w)
		assert.Equal(t, oapi.ArbitrationViewStatusDeciding, v.Status)
		for _, m := range v.Members {
			assert.Nil(t, m.Vote, "hidden before the close")
		}
		assert.Equal(t, "provisional|"+c.verdict+"|null", h.claimState(c.claim), "still paused")

		h.clk.Advance(time.Minute)
		w = h.vote(arbs[2], ids.NewULID(), c.arb, "uphold", "同意异议：多数意见忽略了证据二的问题。")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		v = arbView(t, w)
		assert.Equal(t, oapi.ArbitrationViewStatusClosed, v.Status)
		require.NotNil(t, v.Outcome)
		assert.Equal(t, oapi.ArbitrationViewOutcome("upheld"), *v.Outcome)
		assert.Equal(t, oapi.ArbitrationViewClosedBy("vote"), *v.ClosedBy)
		assert.Nil(t, v.DueAt)
		assert.Empty(t, v.AllowedActions)
		voted := 0
		for _, m := range v.Members {
			if m.Vote != nil {
				voted++
				assert.Equal(t, oapi.ArbMemberVote("uphold"), *m.Vote)
				assert.NotNil(t, m.Reason)
			}
		}
		assert.Equal(t, 2, voted)

		assert.Equal(t, "provisional|"+decision+"|"+h.clk.Now().Add(rvObservation).UTC().Format(time.RFC3339),
			h.claimState(c.claim), "C9: the verdict is the dissenter's vote, the observation restarts")
		ev := h.rvEvents(c.claim, arbitration.EventReviewClosed)
		require.Len(t, ev, 1)
		assert.Equal(t, []string{"arbitration_id", "claim_id", "closed_by", "outcome", "panel_id", "verdict"}, keysOf(ev[0]))
		assert.Equal(t, "upheld", ev[0]["outcome"])
		assert.Equal(t, "vote", ev[0]["closed_by"])
		assert.Equal(t, decision, ev[0]["verdict"])
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1
			AND event_type = 'claim.status_changed' AND payload->'payload'->>'verdict' = $2`, c.claim, decision))

		d := arbView(t, h.getArb(c.dissenter, c.arb))
		assert.Equal(t, oapi.ArbitrationViewStatusClosed, d.Status)
		h.step("/api/v1/arbitrations/"+c.arb+"/vote", arbs[1], `{"vote":"dismiss","reason":"这是一条足够长的裁决理由。"}`, http.StatusConflict)
		assert.Zero(t, h.ledgerRows(append(append([]string{c.creator}, c.reviewers...), arbs...)...), "no points")
	}
}

// TestFR_RV_8_DismissedKeepsVerdict_Integration: R3v + R4. Two dismiss votes close the case dismissed: the verdict
// stays, the claim stays provisional, the observation restarts (C8, no claim event); review.arbitration_closed carries
// the unchanged verdict. A replayed closing vote answers the same and writes nothing more.
func TestFR_RV_8_DismissedKeepsVerdict_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.reviewDeciding("refuted")
	h.step("/api/v1/arbitrations/"+c.arb+"/vote", arbs[1], `{"vote":"dismiss","reason":"多数意见的证据更可靠。"}`, http.StatusOK)
	key := ids.NewULID()
	w := h.vote(arbs[2], key, c.arb, "dismiss", "驳回异议：两份证据互相印证。")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, oapi.ArbitrationViewOutcome("dismissed"), *arbView(t, w).Outcome)
	want := "provisional|" + c.verdict + "|" + h.clk.Now().Add(rvObservation).UTC().Format(time.RFC3339)
	assert.Equal(t, want, h.claimState(c.claim))
	ev := h.rvEvents(c.claim, arbitration.EventReviewClosed)
	require.Len(t, ev, 1)
	assert.Equal(t, "dismissed", ev[0]["outcome"])
	assert.Equal(t, c.verdict, ev[0]["verdict"])
	assert.Zero(t, h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'claim.status_changed'`, c.claim),
		"C8 changes no state and no verdict: no claim event (CI-B-020 (4))")

	h.clk.Advance(time.Hour)
	again := h.vote(arbs[2], key, c.arb, "dismiss", "驳回异议：两份证据互相印证。")
	require.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, norm(w.Body.Bytes()), norm(again.Body.Bytes()))
	assert.Equal(t, want, h.claimState(c.claim), "the replay does not restart the observation again")
	assert.Len(t, h.rvEvents(c.claim, arbitration.EventReviewClosed), 1)
}

// TestFR_RV_8_E64_StatementTimeout_Integration: R3d. Before the deadline the scan does nothing; at the deadline a
// statement is refused (409) and the scan closes the case: dismissed by default, applicant_defaulted, the verdict
// unchanged and the observation restarted (R4). Two scanners at once close it once; a third run finds nothing. No
// points.
func TestFR_RV_8_E64_StatementTimeout_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, svc := h.reviewAwaiting("refuted")
	dc := svc.LoadDue(context.Background())

	h.clk.Advance(48*time.Hour - time.Second)
	res, err := svc.HandleDue(context.Background(), h.pool, c.arb, dc, h.clk.Now())
	require.NoError(t, err)
	assert.Equal(t, arbitration.DueBusyOrMoved, res.Did, "not due yet")

	h.clk.Advance(time.Second)
	h.step("/api/v1/arbitrations/"+c.arb+"/statement", c.dissenter, `{"text":"我投的是少数意见，理由如下：证据二的来源不可靠。"}`, http.StatusConflict)
	results := make([]arbitration.DueResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = svc.HandleDue(context.Background(), h.pool, c.arb, dc, h.clk.Now())
		}(i)
	}
	wg.Wait()
	closed := 0
	for i := range results {
		require.NoError(t, errs[i])
		if results[i].Did == arbitration.DueClosed {
			closed++
			assert.Equal(t, arbitration.OutcomeDismissed, results[i].Outcome)
			assert.Equal(t, c.claim, results[i].ClaimID)
		}
	}
	assert.Equal(t, 1, closed, "two scanners close the case once")
	assert.Equal(t, "closed|dismissed|default|true|false", h.str(`SELECT status || '|' || outcome || '|' || closed_by || '|'
		|| applicant_defaulted || '|' || respondent_defaulted FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, "provisional|"+c.verdict+"|"+h.clk.Now().Add(rvObservation).UTC().Format(time.RFC3339), h.claimState(c.claim))
	ev := h.rvEvents(c.claim, arbitration.EventReviewClosed)
	require.Len(t, ev, 1)
	assert.Equal(t, "default", ev[0]["closed_by"])
	assert.Equal(t, c.verdict, ev[0]["verdict"])

	res, err = svc.HandleDue(context.Background(), h.pool, c.arb, dc, h.clk.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, arbitration.DueBusyOrMoved, res.Did, "a closed case is never due again")
	v := arbView(t, h.getArb(c.dissenter, c.arb))
	assert.True(t, v.ApplicantDefaulted)
	assert.False(t, v.RespondentDefaulted)
	assert.Zero(t, h.ledgerRows(append(append([]string{c.creator}, c.reviewers...), arbs...)...), "no points")
}

// TestFR_RV_8_RecuseAndExpiry_Integration: A8 and the deciding expiry apply to kind review with R3's exclusions: a
// recusal draws a replacement that is never a panel reviewer or the creator; at the deciding deadline the seats that
// have not voted are replaced the same way and the case stays deciding (the scan never decides).
func TestFR_RV_8_RecuseAndExpiry_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.reviewDeciding("supported")
	excluded := append([]string{c.creator}, c.reviewers...)
	for _, u := range excluded {
		h.eligible(u, 95, 6)
	}
	spare := h.arbitrators(3)
	allow := append(append(append([]string{}, excluded...), arbs...), spare...)
	svc := h.assigner(c.claim, allow...)
	e := h.scopedEngine(c.claim, allow...)

	w := h.recuse(e, arbs[0], ids.NewULID(), c.arb, "与评审员相识，申请回避")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	active := h.active(c.arb)
	assert.Len(t, active, 3)
	for _, u := range excluded {
		assert.NotContains(t, active, u)
	}
	assert.NotContains(t, active, arbs[0])

	h.step("/api/v1/arbitrations/"+c.arb+"/vote", arbs[1], `{"vote":"dismiss","reason":"这是一条足够长的裁决理由。"}`, http.StatusOK)
	h.clk.Advance(49 * time.Hour)
	res, err := svc.HandleDue(context.Background(), h.pool, c.arb, svc.LoadDue(context.Background()), h.clk.Now())
	require.NoError(t, err)
	require.Equal(t, arbitration.DueReplaced, res.Did)
	for _, u := range append(excluded, arbs[0]) {
		assert.NotContains(t, res.Replaced, u)
	}
	assert.Equal(t, "deciding", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	assert.Contains(t, h.active(c.arb), arbs[1], "the cast vote stays")
	assert.Equal(t, "provisional|"+c.verdict+"|null", h.claimState(c.claim), "the expiry never decides")
}

// active is the ids of the case's active seats, ascending.
func (h *arbHarness) active(arb string) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT arbitrator_id FROM arbitration_members
		WHERE arbitration_id = $1 AND status = 'active' ORDER BY arbitrator_id`, arb)
	require.NoError(h.t, err)
	var out []string
	for rows.Next() {
		var s string
		require.NoError(h.t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(h.t, rows.Err())
	return out
}

// TestFR_RV_8_PanelArbitrations_Integration: the read-only functions module B uses (CI-B-017 (5)) on the pool and on
// a transaction: the arbitration id of each panel that has one, nothing for the others or a malformed id.
func TestFR_RV_8_PanelArbitrations_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.reviewAccepted("refuted")
	free := h.dissentClaim("supported")
	ctx := context.Background()
	m, err := arbitration.PanelArbitrations(ctx, h.pool, []string{c.panel, free.panel, "x"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{c.panel: c.arb}, m)
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	has, err := arbitration.PanelHasArbitration(ctx, tx, c.panel)
	require.NoError(t, err)
	assert.True(t, has)
	has, err = arbitration.PanelHasArbitration(ctx, tx, free.panel)
	require.NoError(t, err)
	assert.False(t, has)
	empty, err := arbitration.PanelArbitrations(ctx, h.pool, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)

	// the production adapter's read-only facts (adapters.Reviews.Panel)
	pf, err := adapters.Reviews{}.Panel(ctx, tx, c.panel)
	require.NoError(t, err)
	assert.Equal(t, arbitration.PanelFacts{ClaimID: c.claim, Decision: "refuted", Verdict: "supported",
		ClaimCreatorID: c.creator, PanelReviewerIDs: c.reviewers}, pf)
}

// TestFR_RV_8_ConcurrentWrites_Integration: the write paths of kind review on a pool of 2 connections (AGENTS.md §8,
// review finding 1). 12 statements by the dissenter with 12 keys: one 200, eleven 409, one move to deciding. Then 12
// uphold votes (each of the three arbitrators with 4 keys) at once: exactly two 200 (the first two seats; the second
// closes), the rest 409; one close, one review.arbitration_closed, one claim.status_changed (C9), the verdict flipped
// once.
func TestFR_RV_8_ConcurrentWrites_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c, arbs, _ := h.reviewAwaiting("refuted")
	run := func(n int, send func(i int) *httptest.ResponseRecorder) (ok, conflict int) {
		codes := make([]int, n)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i] = send(i).Code
			}(i)
		}
		wg.Wait()
		for _, code := range codes {
			switch code {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				conflict++
			default:
				t.Errorf("unexpected status %d", code)
			}
		}
		return ok, conflict
	}
	ok, conflict := run(12, func(int) *httptest.ResponseRecorder {
		return h.send(http.MethodPost, "/api/v1/arbitrations/"+c.arb+"/statement", c.dissenter, ids.NewULID(),
			`{"text":"我投的是少数意见，理由如下：证据二的来源不可靠。"}`)
	})
	assert.Equal(t, [2]int{1, 11}, [2]int{ok, conflict}, "statements")
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitration_statements WHERE arbitration_id = $1`, c.arb))
	assert.Len(t, h.rvEvents(c.claim, arbitration.EventReviewStatusChanged), 2)

	ok, conflict = run(12, func(i int) *httptest.ResponseRecorder {
		return h.vote(arbs[i%3], ids.NewULID(), c.arb, "uphold", "异议成立：证据二的来源确实不可靠。")
	})
	assert.Equal(t, [2]int{2, 10}, [2]int{ok, conflict}, "votes")
	assert.Equal(t, "closed|upheld", h.str(`SELECT status || '|' || outcome FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND vote IS NOT NULL`, c.arb))
	assert.Len(t, h.rvEvents(c.claim, arbitration.EventReviewClosed), 1)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'claim.status_changed'`, c.claim))
	assert.Equal(t, "provisional|refuted|"+h.clk.Now().Add(rvObservation).UTC().Format(time.RFC3339), h.claimState(c.claim))
}

// TestFR_RV_8_ClaimMovedRollsBack_Integration: when module B refuses the claim side of the close (the claim is no
// longer provisional: ErrVerdictConflict), the closing vote is 409 ILLEGAL_STATE_TRANSITION and nothing is written —
// not the vote, not the close, not an event (review finding 2). Today no path makes a paused claim final; the test
// forces it by hand.
func TestFR_RV_8_ClaimMovedRollsBack_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.reviewDeciding("refuted")
	h.step("/api/v1/arbitrations/"+c.arb+"/vote", arbs[0], `{"vote":"dismiss","reason":"多数意见的证据更可靠。"}`, http.StatusOK)
	h.exec(`UPDATE claims SET verdict_state = 'final' WHERE id = $1`, c.claim)
	state := h.claimState(c.claim)
	w := h.vote(arbs[1], ids.NewULID(), c.arb, "dismiss", "驳回异议：两份证据互相印证。")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()))
	assert.Equal(t, "deciding", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND vote IS NOT NULL`, c.arb))
	assert.Empty(t, h.rvEvents(c.claim, arbitration.EventReviewClosed))
	assert.Equal(t, state, h.claimState(c.claim))
}

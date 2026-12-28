//go:build integration

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-AR-2 (PRD 3.5; docs/state-machines.md §2 A2, A7, §1 B15): three arbitrators drawn by weighted random among the
// eligible users, the parties and earlier members excluded; fewer than three eligible leaves the case accepted with an
// alert; a signed vote per seat, 2 of 3 identical votes close the case; outcome poster refunds the reward and releases
// the hold (B15) in the same transaction. Outcome taker (B14): fr_ar_5_integration_test.go.
//
// The dev database is shared by every package and agent, so other tests leave eligible arbitrators in every domain.
// The A2 tests therefore use the production adapter (adapters.Arbitrators, the real SQL) scoped to the users each test
// made (scopedArbitrators), so the draw is deterministic in who may be drawn; TestFR_AR_2_Eligibility_Integration
// checks the adapter's rules unscoped.

// scopedArbitrators is adapters.Arbitrators limited to allow, and to the claim claim when it is set (the scan test:
// cases of other tests in the shared database find nobody).
type scopedArbitrators struct {
	allow map[string]bool
	claim string
}

func (s scopedArbitrators) Eligible(ctx context.Context, tx pgx.Tx, f arbitration.ArbitratorFilter) ([]string, error) {
	all, err := adapters.Arbitrators{}.Eligible(ctx, tx, f)
	if err != nil || (s.claim != "" && f.ClaimID != s.claim) {
		return nil, err
	}
	out := []string{}
	for _, u := range all {
		if s.allow[u] {
			out = append(out, u)
		}
	}
	return out, nil
}

// assigner is the arbitration service with the mounted deps, its candidates scoped to allow.
func (h *arbHarness) assigner(claim string, allow ...string) *arbitration.Service {
	ad := h.ad
	set := map[string]bool{}
	for _, u := range allow {
		set[u] = true
	}
	ad.Arbitrators = scopedArbitrators{allow: set, claim: claim}
	return arbitration.NewService(ad)
}

func (h *arbHarness) exec(sql string, args ...any) {
	h.t.Helper()
	_, err := h.pool.Exec(context.Background(), sql, args...)
	require.NoError(h.t, err)
}

// eligible turns u into an arbitrator of domain health with score and reviews review votes cast (on closed panels of a
// folded claim, as the dev seed does): reviewer and arbitrator switches on.
func (h *arbHarness) eligible(u string, score, reviews int) {
	h.t.Helper()
	h.exec(`UPDATE users SET is_reviewer = true, is_arbitrator = true WHERE id = $1`, u)
	h.exec(`INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'health'::yt_domain, $3)
		ON CONFLICT (user_id, domain) DO UPDATE SET score = EXCLUDED.score`, ids.NewULID(), u, score)
	if reviews == 0 {
		return
	}
	c := testenv.NewClaim(h.t, h.pool, h.user(), true)
	for i := 0; i < reviews; i++ {
		panel := ids.NewULID()
		h.exec(`INSERT INTO review_panels (id, claim_id, status) VALUES ($1, $2, 'closed')`, panel, c.ID)
		h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', 'insufficient', '测试评审记录', now())`, ids.NewULID(), panel, u)
	}
}

// arbitrators makes n new eligible arbitrators (score 90, 5 reviews), ascending id.
func (h *arbHarness) arbitrators(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = h.user()
		h.eligible(out[i], 90, 5)
	}
	sort.Strings(out)
	return out
}

// arbCase is a rejected bounty of reward taken to arbitration (B13 + A1): an accepted case.
type arbCase struct {
	arbBounty
	arb, claim string
}

func (h *arbHarness) accepted(reward int64) arbCase { return h.acceptedBy(h.user(), reward) }

// acceptedBy is accepted with a given poster (see rejectedBy).
func (h *arbHarness) acceptedBy(poster string, reward int64) arbCase {
	h.t.Helper()
	b := h.rejectedBy(poster, reward)
	w := h.request(b.taker, ids.NewULID(), b.id)
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return arbCase{arbBounty: b, arb: arbView(h.t, w).Id, claim: h.str(`SELECT claim_id FROM bounties WHERE id = $1`, b.id)}
}

// members are the case's seats as "arbitrator_id|status|vote", ordered by arbitrator id.
func (h *arbHarness) members(arb string) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT arbitrator_id || '|' || status || '|' || COALESCE(vote, '-')
		FROM arbitration_members WHERE arbitration_id = $1 ORDER BY arbitrator_id`, arb)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(h.t, err)
	return out
}

// deciding assigns allow (exactly 3) to an accepted case and moves it to deciding as A3 → A6 would (a fixture: A3–A6
// are FR-AR-4 and FR-AR-3). Returns the three arbitrators.
func (h *arbHarness) deciding(c arbCase, allow []string) []string {
	h.t.Helper()
	res, err := h.assigner(c.claim, allow...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(h.t, err)
	require.Len(h.t, res.ArbitratorIDs, 3, res.Skip)
	h.exec(`UPDATE arbitrations SET status = 'deciding', round = 3, due_at = $2 WHERE id = $1`, c.arb, h.clk.Now().Add(48*time.Hour))
	return res.ArbitratorIDs
}

func (h *arbHarness) vote(user, key, arb, vote, reason string) *httptest.ResponseRecorder {
	return h.send(http.MethodPost, "/api/v1/arbitrations/"+arb+"/vote", user, key, mustJSON(map[string]any{"vote": vote, "reason": reason}))
}

// caseWritten counts what a vote could have written: votes cast, closed cases, bounty events, outbox rows, ledger txns.
func (h *arbHarness) caseWritten(c arbCase) [5]int64 {
	return [5]int64{
		h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND vote IS NOT NULL`, c.arb),
		h.count(`SELECT count(*) FROM arbitrations WHERE id = $1 AND status = 'closed'`, c.arb),
		h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id = $1`, c.id),
		h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1`, c.id),
		h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, c.id),
	}
}

const (
	reasonPoster = "接单人提交的证据与验收标准不符，发起人拒绝合理"
	reasonTaker  = "接单人提供了原始出处，发起人的拒绝理由不成立"
)

// TestFR_AR_2_Assign_Integration: A2 draws three of the eligible users. The poster and the taker are eligible
// arbitrators too and an earlier (recused) member of the case is eligible as well: none of them is drawn. The case
// moves to awaiting_statements with due_at = now + 48 h and writes arbitration.status_changed; the arbitrators read
// the case (my_role arbitrator, nicknames, nothing to do yet); running A2 again changes nothing.
func TestFR_AR_2_Assign_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200)
	h.eligible(c.poster, 95, 6)
	h.eligible(c.taker, 95, 6)
	earlier := h.user()
	h.eligible(earlier, 95, 6)
	h.exec(`INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, status, recuse_reason) VALUES ($1, $2, $3, 'recused', '与一方相识')`,
		ids.NewULID(), c.arb, earlier)
	arbs := h.arbitrators(3)
	before := h.written(c.id)
	version := h.count(`SELECT version FROM arbitrations WHERE id = $1`, c.arb)

	svc := h.assigner(c.claim, append([]string{c.poster, c.taker, earlier}, arbs...)...)
	res, err := svc.Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	assert.Equal(t, arbs, res.ArbitratorIDs, "the three outsiders; never a party or an earlier member")
	assert.Equal(t, 3, res.Candidates)
	assert.Equal(t, sortedStrings([]string{arbs[0] + "|active|-", arbs[1] + "|active|-", arbs[2] + "|active|-", earlier + "|recused|-"}),
		h.members(c.arb))

	due := h.clk.Now().Add(48 * time.Hour).UTC()
	assert.Equal(t, "awaiting_statements|0", h.str(`SELECT status || '|' || round FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, version+1, h.count(`SELECT version FROM arbitrations WHERE id = $1`, c.arb))
	var gotDue time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT due_at FROM arbitrations WHERE id = $1`, c.arb).Scan(&gotDue))
	assert.True(t, due.Equal(gotDue), "due_at = now + arbitration.statement_hours: %v vs %v", due, gotDue)
	assert.Equal(t, [4]int64{before[0], before[1], before[2] + 1, before[3]}, h.written(c.id), "one outbox row, no bounty event, no money")
	// arbitrator_ids: the three assigned, so the notification consumer knows whom to tell (CI-A-023 (3))
	assert.JSONEq(t, `{"round": 0, "bounty_id": "`+c.id+`", "to_status": "awaiting_statements", "from_status": "accepted", "arbitration_id": "`+c.arb+`",
		"arbitrator_ids": ["`+strings.Join(res.ArbitratorIDs, `", "`)+`"]}`,
		h.str(`SELECT (payload->'payload')::text FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed'`, c.id))
	assert.Equal(t, "bounty.events|"+c.id+"|bounty", h.str(`SELECT topic || '|' || partition_key || '|' || aggregate_type
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed'`, c.id))
	assert.Equal(t, "arbitrating|held", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))

	for _, a := range arbs {
		w := h.getArb(a, c.arb)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		v := arbView(t, w)
		assert.Equal(t, oapi.ArbitrationViewMyRoleArbitrator, v.MyRole)
		assert.Equal(t, oapi.ArbitrationViewStatusAwaitingStatements, v.Status)
		require.NotNil(t, v.DueAt)
		assert.True(t, due.Equal(*v.DueAt))
		assert.Len(t, v.Members, 4)
		for _, m := range v.Members {
			assert.NotEmpty(t, m.Nickname)
			assert.False(t, m.Voted)
		}
		assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsRecuse}, v.AllowedActions,
			"no vote before deciding, no statement for an arbitrator; recusal (A8, FR-AR-6) only")
	}
	assert.Equal(t, http.StatusForbidden, h.getArb(earlier, c.arb).Code, "a recused member is not one of the case")

	again, err := svc.Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	assert.Equal(t, arbitration.SkipBusy, again.Skip)
	assert.Empty(t, again.ArbitratorIDs)
	assert.Len(t, h.members(c.arb), 4, "nothing more written")
	assert.Equal(t, [4]int64{before[0], before[1], before[2] + 1, before[3]}, h.written(c.id))
}

func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// TestFR_AR_2_TooFewArbitrators_Integration: with two eligible users the case stays accepted, nothing is written and
// the scan logs the alert; once a third becomes eligible the next scan assigns all three.
func TestFR_AR_2_TooFewArbitrators_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.arbitrators(3)
	before := h.written(c.id)

	var logs bytes.Buffer
	ad := h.ad
	ad.Log = logging.NewTo(&logs, "worker", "warn")
	ad.Arbitrators = scopedArbitrators{allow: map[string]bool{arbs[0]: true, arbs[1]: true}, claim: c.claim}
	res, err := arbitration.NewService(ad).ScanAssign(context.Background(), h.pool, 50)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, res.FewArbitrators, 1)
	assert.Equal(t, "accepted", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	assert.Empty(t, h.members(c.arb))
	assert.Equal(t, before, h.written(c.id), "nothing written")
	assert.Contains(t, logs.String(), `"alert":"arbitration_too_few_arbitrators"`)
	assert.Contains(t, logs.String(), `"arbitration_id":"`+c.arb+`"`)
	assert.Contains(t, logs.String(), `"candidates":2`)
	assert.Equal(t, http.StatusOK, h.getArb(c.taker, c.arb).Code)

	ad.Arbitrators = scopedArbitrators{allow: map[string]bool{arbs[0]: true, arbs[1]: true, arbs[2]: true}, claim: c.claim}
	res, err = arbitration.NewService(ad).ScanAssign(context.Background(), h.pool, 1) // page size 1: the scan pages on
	require.NoError(t, err)
	assert.GreaterOrEqual(t, res.Assigned, 1)
	assert.Equal(t, "awaiting_statements", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, []string{arbs[0] + "|active|-", arbs[1] + "|active|-", arbs[2] + "|active|-"}, h.members(c.arb))
}

// TestFR_AR_2_ConcurrentAssign_Integration: 12 concurrent A2 attempts for one case on a pool of 2 connections
// (AGENTS.md §8): exactly one assigns, three seats, one event; the others skip.
func TestFR_AR_2_ConcurrentAssign_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c := h.accepted(100)
	arbs := h.arbitrators(5)
	svc := h.assigner(c.claim, arbs...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	results := make([]arbitration.AssignResult, 12)
	errs := make([]error, 12)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = svc.Assign(ctx, h.pool, c.arb)
		}(i)
	}
	wg.Wait()
	won := 0
	for i := range results {
		require.NoError(t, errs[i])
		if len(results[i].ArbitratorIDs) > 0 {
			won++
		} else {
			assert.Equal(t, arbitration.SkipBusy, results[i].Skip)
		}
	}
	assert.Equal(t, 1, won)
	assert.Len(t, h.members(c.arb), 3)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.status_changed'`, c.id))
}

// TestFR_AR_2_WeightedByOpenWork_Integration: the draw prefers arbitrators with fewer open seats. Four candidates;
// one sits on 6 open cases (seats without a vote in cases that are not closed). Over 40 draws with a real random
// source it is drawn clearly less often than each of the others (expected about 10 of 40 against 40 of 40 for the
// three: weight 1/7 against 1). Seats with a vote, recused seats and seats in closed cases are not open work.
func TestFR_AR_2_WeightedByOpenWork_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	arbs := h.arbitrators(4)
	busy := arbs[0]
	for i := 0; i < 6; i++ {
		c := h.accepted(10)
		h.exec(`INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id) VALUES ($1, $2, $3)`, ids.NewULID(), c.arb, busy)
	}
	// not open work: a voted seat, a recused seat (in open cases)
	c1, c2 := h.accepted(10), h.accepted(10)
	h.exec(`INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, vote, reason, voted_at) VALUES ($1, $2, $3, 'poster', '理由理由理由理由理由', now())`,
		ids.NewULID(), c1.arb, arbs[1])
	h.exec(`INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, status) VALUES ($1, $2, $3, 'recused')`, ids.NewULID(), c2.arb, arbs[2])

	drawn := map[string]int{}
	for i := 0; i < 40; i++ {
		c := h.accepted(10)
		res, err := h.assigner(c.claim, arbs...).Assign(context.Background(), h.pool, c.arb)
		require.NoError(t, err)
		require.Len(t, res.ArbitratorIDs, 3)
		for _, a := range res.ArbitratorIDs {
			drawn[a]++
		}
		// release the seats again so every draw sees the same open work
		h.exec(`DELETE FROM arbitration_members WHERE arbitration_id = $1`, c.arb)
	}
	t.Logf("draws of 40: busy %d, others %d %d %d", drawn[busy], drawn[arbs[1]], drawn[arbs[2]], drawn[arbs[3]])
	for _, a := range arbs[1:] {
		assert.Greater(t, drawn[a], drawn[busy]+10, "fewer open seats, more weight")
	}
}

// TestFR_AR_2_Eligibility_Integration: the production adapter (no scope) applies every rule of PRD 2.2 / A2: human,
// status normal, both switches, reputation ≥ 80 in the claim's domain, ≥ 5 review votes cast, not excluded.
func TestFR_AR_2_Eligibility_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	claim := testenv.NewClaim(t, h.pool, h.user(), false) // domain health

	ok := h.user()
	h.eligible(ok, 80, 5) // exactly at both thresholds
	excluded := h.user()
	h.eligible(excluded, 99, 9)
	lowRep := h.user()
	h.eligible(lowRep, 79, 9)
	fewReviews := h.user()
	h.eligible(fewReviews, 99, 4)
	switchOff := h.user()
	h.eligible(switchOff, 99, 9)
	h.exec(`UPDATE users SET is_arbitrator = false WHERE id = $1`, switchOff)
	banned := h.user()
	h.eligible(banned, 99, 9)
	h.exec(`UPDATE users SET status = 'banned' WHERE id = $1`, banned)
	otherDomain := h.user()
	h.exec(`UPDATE users SET is_reviewer = true, is_arbitrator = true WHERE id = $1`, otherDomain)
	h.exec(`INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'finance'::yt_domain, 99)`, ids.NewULID(), otherDomain)
	h.eligible(otherDomain, 0, 9) // health 0, finance 99
	assignedOnly := h.user()      // a pending review task is not a review done
	h.eligible(assignedOnly, 99, 4)
	openVote := h.user() // 4 completed reviews and a vote on a panel that is still open: not 5 completed reviews
	h.eligible(openVote, 99, 4)
	pc := testenv.NewClaim(t, h.pool, h.user(), true)
	panel := ids.NewULID()
	h.exec(`INSERT INTO review_panels (id, claim_id, status) VALUES ($1, $2, 'open')`, panel, pc.ID)
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status) VALUES ($1, $2, $3, 'assigned')`, ids.NewULID(), panel, assignedOnly)
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
		VALUES ($1, $2, $3, 'voted', 'supported', '测试评审记录', now())`, ids.NewULID(), panel, openVote)
	full := h.user() // the control: 5 completed reviews plus one vote on the open panel
	h.eligible(full, 99, 5)
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
		VALUES ($1, $2, $3, 'voted', 'supported', '测试评审记录', now())`, ids.NewULID(), panel, full)

	var got []string
	require.NoError(t, pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		got, err = adapters.Arbitrators{}.Eligible(ctx, tx, arbitration.ArbitratorFilter{
			ClaimID: claim.ID, MinReputation: 80, MinReviews: 5, Exclude: []string{excluded},
		})
		return err
	}))
	assert.True(t, sort.StringsAreSorted(got))
	assert.Contains(t, got, ok)
	assert.Contains(t, got, full)
	for name, u := range map[string]string{"excluded": excluded, "reputation 79": lowRep, "4 reviews": fewReviews,
		"switch off": switchOff, "banned": banned, "reputation in another domain": otherDomain, "assigned, not voted": assignedOnly,
		"vote on an open panel": openVote} {
		assert.NotContains(t, got, u, name)
	}
}

// TestFR_AR_2_VotePosterWins_Integration: A7 then B15. The first vote (poster) is stored and hidden from the other
// arbitrators and the parties; a taker vote is stored and 1:1 closes nothing; the next poster vote makes 2 of 3 and closes the
// case: outcome poster, closed_by vote, no compensation; the bounty is refunded (P-REFUND) and the whole hold is
// released (P-RELEASE) in the same transaction; arbitration.closed and bounty.status_changed are written.
func TestFR_AR_2_VotePosterWins_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200) // hold 40; the poster was funded with exactly 241
	arbs := h.deciding(c, h.arbitrators(3))
	require.Equal(t, int64(0), h.balance(c.poster, "available"))
	require.Equal(t, int64(240), h.balance(c.poster, "frozen"))
	takerAvail := h.balance(c.taker, "available")

	w := h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	v := arbView(t, w)
	assert.Equal(t, oapi.ArbitrationViewStatusDeciding, v.Status)
	assert.Empty(t, v.AllowedActions, "voted: nothing left to do")
	assert.Equal(t, []string{arbs[0] + "|active|poster", arbs[1] + "|active|-", arbs[2] + "|active|-"}, h.members(c.arb))
	assert.Equal(t, reasonPoster, h.str(`SELECT reason FROM arbitration_members WHERE arbitrator_id = $1 AND arbitration_id = $2`, arbs[0], c.arb))

	// nobody sees a vote or a reason before the case closes, the voter's own answer included
	for _, u := range []string{arbs[0], arbs[1], arbs[2], c.poster, c.taker} {
		w := h.getArb(u, c.arb)
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), reasonPoster, u)
		assert.NotContains(t, w.Body.String(), `"vote":"`, u) // the contract now has ArbMember.vote: null until the case closes (CI-A-023 (2))
		voted := 0
		for _, m := range arbView(t, w).Members {
			if m.Voted {
				voted++
			}
			assert.Nil(t, m.Vote, "vote is null before the case closes, for %s", u)
			assert.Nil(t, m.Reason, "reason is null before the case closes, for %s", u)
		}
		assert.Equal(t, 1, voted)
		assert.Contains(t, w.Body.String(), `"vote":null`, u)
		assert.Contains(t, w.Body.String(), `"reason":null`, u)
	}
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsVote, oapi.ArbitrationViewAllowedActionsRecuse},
		arbView(t, h.getArb(arbs[1], c.arb)).AllowedActions)
	assert.Empty(t, arbView(t, h.getArb(c.poster, c.arb)).AllowedActions)

	ledgerBefore := h.written(c.id)[3]
	w = h.vote(arbs[1], ids.NewULID(), c.arb, "taker", reasonTaker)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "deciding", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb), "1:1 does not close")
	assert.Equal(t, ledgerBefore, h.written(c.id)[3], "no money moved yet")

	before := h.written(c.id)
	closedBefore := h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type IN ('arbitration.closed', 'bounty.status_changed')`, c.id)
	w = h.vote(arbs[2], ids.NewULID(), c.arb, "poster", reasonPoster+"（第三票）")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	v = arbView(t, w)
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, v.Status)
	require.NotNil(t, v.Outcome)
	assert.Equal(t, oapi.ArbitrationViewOutcomePoster, *v.Outcome)
	require.NotNil(t, v.ClosedBy)
	assert.Equal(t, oapi.ArbitrationViewClosedByVote, *v.ClosedBy)
	assert.Equal(t, oapi.Points(0), v.Compensation)
	assert.Equal(t, oapi.Points(40), v.CompensationHold)
	assert.Nil(t, v.DueAt)
	assert.Empty(t, v.AllowedActions)

	// B15: reward and hold back to the poster, the 1-point fee kept, the taker unchanged
	assert.Equal(t, int64(240), h.balance(c.poster, "available"))
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, takerAvail, h.balance(c.taker, "available"))
	assert.Equal(t, "refunded|released", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
	assert.Equal(t, "arbitrating|refunded|system|arbitrated", h.str(`SELECT from_status || '|' || to_status || '|' || actor_type
		|| '|' || reason FROM bounty_events WHERE bounty_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, c.id))
	after := h.written(c.id)
	assert.Equal(t, before[0], after[0], "no new arbitration")
	assert.Equal(t, before[1]+1, after[1], "one bounty event")
	assert.Equal(t, before[3]+2, after[3], "two ledger txns: P-REFUND and P-RELEASE")
	assert.Equal(t, closedBefore+2, h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1
		AND event_type IN ('arbitration.closed', 'bounty.status_changed')`, c.id), "bounty.status_changed and arbitration.closed")
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1
		AND biz_key IN ('bounty:' || $1 || ':refund', 'bounty:' || $1 || ':hold_release')`, c.id), "P-REFUND and P-RELEASE, once each")
	assert.Equal(t, `{"ratio": null, "rounds": 3, "outcome": "poster", "bounty_id": "`+c.id+`", "closed_by": "vote", "compensation": 0, "arbitration_id": "`+c.arb+`"}`,
		h.str(`SELECT (payload->'payload')::text FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	assert.Equal(t, "closed|poster|vote|0", h.str(`SELECT status || '|' || outcome || '|' || closed_by || '|' || compensation
		FROM arbitrations WHERE id = $1`, c.arb))

	// closed: nobody may vote any more, and the parties read the result
	assert.Equal(t, http.StatusConflict, h.vote(arbs[1], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, arbView(t, h.getArb(c.taker, c.arb)).Status)

	// closed: every reader of the case (the parties, the active arbitrators) sees each vote and its reason, signed with
	// the arbitrator's nickname (A7, CI-A-023 (2)); anyone else is still 403 and sees nothing
	want := map[string]string{}
	for i, vr := range [][2]string{{"poster", reasonPoster}, {"taker", reasonTaker}, {"poster", reasonPoster + "（第三票）"}} {
		want[h.str(`SELECT nickname FROM users WHERE id = $1`, arbs[i])] = vr[0] + "|" + vr[1]
	}
	for _, u := range []string{c.poster, c.taker, arbs[0], arbs[1], arbs[2]} {
		got := map[string]string{}
		for _, m := range arbView(t, h.getArb(u, c.arb)).Members {
			require.NotNil(t, m.Vote, u)
			require.NotNil(t, m.Reason, u)
			got[m.Nickname] = string(*m.Vote) + "|" + *m.Reason
		}
		assert.Equal(t, want, got, u)
	}
	stranger := h.getArb(h.user(), c.arb)
	assert.Equal(t, http.StatusForbidden, stranger.Code)
	assert.NotContains(t, stranger.Body.String(), reasonPoster)
}

// TestFR_AR_2_TwoVotesClose_Integration: two identical votes close at once; the third arbitrator can no longer vote
// (409) and nothing more is written.
func TestFR_AR_2_TwoVotesClose_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(150) // hold 30
	arbs := h.deciding(c, h.arbitrators(3))
	require.Equal(t, http.StatusOK, h.vote(arbs[2], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	w := h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, arbView(t, w).Status)
	assert.Equal(t, int64(180), h.balance(c.poster, "available"))

	snap := h.caseWritten(c)
	w = h.vote(arbs[1], ids.NewULID(), c.arb, "taker", reasonTaker)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.caseWritten(c))
}

// TestFR_AR_2_VoteReplay_Integration: the same Idempotency-Key replays the first answer and writes nothing; a new key
// is a second vote of the same seat: 409, the vote is never edited.
func TestFR_AR_2_VoteReplay_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.deciding(c, h.arbitrators(3))
	key := ids.NewULID()
	first := h.vote(arbs[0], key, c.arb, "poster", reasonPoster)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	snap := h.caseWritten(c)

	again := h.vote(arbs[0], key, c.arb, "poster", reasonPoster)
	assert.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	assert.JSONEq(t, first.Body.String(), again.Body.String())
	assert.Equal(t, snap, h.caseWritten(c))

	w := h.vote(arbs[0], ids.NewULID(), c.arb, "taker", reasonTaker)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.caseWritten(c))
	assert.Equal(t, arbs[0]+"|active|poster", h.members(c.arb)[0])
}

// TestFR_AR_2_WhoMayVote_Integration: only an active arbitrator of the case. The parties, a stranger, an arbitrator of
// another case and a recused member get 403; a guest 401; no key 400; a banned arbitrator 403 ACCOUNT_BANNED. Nothing
// is written; then the control succeeds.
func TestFR_AR_2_WhoMayVote_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	pool := h.arbitrators(5)
	arbs := h.deciding(c, pool[:3])
	recused := h.user()
	h.exec(`INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, status, recuse_reason) VALUES ($1, $2, $3, 'recused', '与一方相识')`,
		ids.NewULID(), c.arb, recused)
	other := h.accepted(100)
	otherArbs := h.deciding(other, pool[2:])
	snap := h.caseWritten(c)

	for _, x := range []struct {
		name, user, key string
		code            int
		err             oapi.ErrorCode
	}{
		{"poster", c.poster, ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"taker", c.taker, ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"stranger", h.user(), ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"arbitrator of another case", otherArbs[2], ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"recused member", recused, ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"guest", "", ids.NewULID(), http.StatusUnauthorized, oapi.LOGINREQUIRED},
		{"no idempotency key", arbs[0], "", http.StatusBadRequest, oapi.IDEMPOTENCYKEYREQUIRED},
	} {
		w := h.vote(x.user, x.key, c.arb, "poster", reasonPoster)
		assert.Equal(t, x.code, w.Code, "%s: %s", x.name, w.Body.String())
		assert.Equal(t, string(x.err), errCodeOf(w.Body.String()), x.name)
	}
	h.accts.Ban(arbs[1])
	w := h.vote(arbs[1], ids.NewULID(), c.arb, "poster", reasonPoster)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, string(oapi.ACCOUNTBANNED), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.caseWritten(c), "nothing written")

	require.Equal(t, http.StatusOK, h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code, "control")
}

// TestFR_AR_2_VoteValidation_Integration: an unknown vote, a reason under 10 or over 1000 characters, a reason with a
// control character, or a body that is not an object → 400 VALIDATION_FAILED; a vote of the review kind on a bounty
// case → 422 VALIDATION_FAILED (ArbVoteRequest). Nothing is written.
func TestFR_AR_2_VoteValidation_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.deciding(c, h.arbitrators(3))
	snap := h.caseWritten(c)
	send := func(body string) *httptest.ResponseRecorder {
		return h.send(http.MethodPost, "/api/v1/arbitrations/"+c.arb+"/vote", arbs[0], ids.NewULID(), body)
	}
	for name, body := range map[string]string{
		"unknown vote":      mustJSON(map[string]any{"vote": "draw", "reason": reasonPoster}),
		"no vote":           mustJSON(map[string]any{"reason": reasonPoster}),
		"reason 9 chars":    mustJSON(map[string]any{"vote": "poster", "reason": "一二三四五六七八九"}),
		"reason 1001 chars": mustJSON(map[string]any{"vote": "poster", "reason": strings.Repeat("理", 1001)}),
		"reason spaces":     mustJSON(map[string]any{"vote": "poster", "reason": "   一二三四五   "}),
		"control char":      mustJSON(map[string]any{"vote": "poster", "reason": "理由理由理由理由理由\u0007"}),
		"array body":        `[]`,
	} {
		w := send(body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
		assert.Equal(t, string(oapi.VALIDATIONFAILED), errCodeOf(w.Body.String()), name)
	}
	for _, kind := range []string{"uphold", "dismiss"} {
		w := send(mustJSON(map[string]any{"vote": kind, "reason": reasonPoster}))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		assert.Equal(t, string(oapi.VALIDATIONFAILED), errCodeOf(w.Body.String()))
	}
	assert.Equal(t, snap, h.caseWritten(c))
	w := send(mustJSON(map[string]any{"vote": "poster", "reason": strings.Repeat("理", 1000)}))
	assert.Equal(t, http.StatusOK, w.Code, "1000 characters is the limit")
}

// TestFR_AR_2_VoteIllegalStates_Integration: only in deciding. An arbitrator of a case in awaiting_statements gets
// 409 ILLEGAL_STATE_TRANSITION and is not offered the vote; an unknown or malformed id is 404. Nothing is written.
func TestFR_AR_2_VoteIllegalStates_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.arbitrators(3)
	res, err := h.assigner(c.claim, arbs...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	require.Len(t, res.ArbitratorIDs, 3)
	snap := h.caseWritten(c)
	for _, st := range []string{"awaiting_statements", "mediating"} {
		if st == "mediating" {
			h.exec(`UPDATE arbitrations SET status = 'mediating', round = 1 WHERE id = $1`, c.arb)
		}
		w := h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster)
		assert.Equal(t, http.StatusConflict, w.Code, st)
		assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()), st)
		assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsRecuse},
			arbView(t, h.getArb(arbs[0], c.arb)).AllowedActions, "%s: not the vote, only recusal (FR-AR-6)", st)
	}
	assert.Equal(t, snap, h.caseWritten(c))
	assert.Equal(t, http.StatusNotFound, h.vote(arbs[0], ids.NewULID(), ids.NewULID(), "poster", reasonPoster).Code)
	assert.Equal(t, http.StatusNotFound, h.vote(arbs[0], ids.NewULID(), "not-a-ulid", "poster", reasonPoster).Code)
}

// TestFR_AR_2_ConcurrentVotes_Integration: 12 vote requests (4 per arbitrator, 12 keys, all poster) on a pool of 2
// connections: exactly two are stored and close the case, the other ten get 409; one arbitration.closed, one refund
// and one release, the poster gets reward + hold back once.
func TestFR_AR_2_ConcurrentVotes_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c := h.accepted(100) // hold 20
	arbs := h.deciding(c, h.arbitrators(3))

	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.vote(arbs[i%3], ids.NewULID(), c.arb, "poster", reasonPoster).Code
		}(i)
	}
	wg.Wait()
	n := map[int]int{}
	for _, code := range codes {
		n[code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 2, http.StatusConflict: 10}, n)
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND vote IS NOT NULL`, c.arb))
	assert.Equal(t, "closed|poster", h.str(`SELECT status || '|' || outcome FROM arbitrations WHERE id = $1`, c.arb))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.closed'`, c.id))
	assert.Equal(t, int64(120), h.balance(c.poster, "available"))
	assert.Equal(t, int64(0), h.balance(c.poster, "frozen"))
	assert.Equal(t, "refunded|released", h.str(`SELECT status || '|' || hold_state FROM bounties WHERE id = $1`, c.id))
}

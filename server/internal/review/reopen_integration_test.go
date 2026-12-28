//go:build integration

package review

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-RV-5: C5 (new evidence during the observation reopens the review; suppressed while a review arbitration pauses
// it), C6 (new evidence after the final verdict: round n settled, verdict_seq + 1), and the overturn recompute (new
// reputation events for the new round, old ones untouched, batched per user, resumable).
//
// As in FR-RV-4, the claims, panels and votes are fixtures with users of the tests' own, so no settlement touches
// another test's users. Panels opened by Reopen draw from the shared database's eligible reviewers unless a test
// limits the draw to its own (aboveEveryone + raise); those panels are never settled.

func (h *harness) reopen(claimID string) OpenResult {
	h.t.Helper()
	res, err := h.svc.Reopen(context.Background(), claimID)
	require.NoError(h.t, err)
	return res
}

// seq returns claims.verdict_seq of claimID.
func (h *harness) seq(claimID string) int {
	return h.count(`SELECT verdict_seq FROM claims WHERE id = $1`, claimID)
}

// scoreIn returns user's score in domain (-1 without a row).
func (h *harness) scoreIn(domain, user string) int {
	h.t.Helper()
	var s int
	err := h.pool.QueryRow(context.Background(), `SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = $2::text`,
		user, domain).Scan(&s)
	if errors.Is(err, pgx.ErrNoRows) {
		return -1
	}
	require.NoError(h.t, err)
	return s
}

// roundRows returns "reason" → number of user's reputation_events in round seq.
func (h *harness) roundRows(user string, seq int) map[string]int {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT reason, count(*) FROM reputation_events
		WHERE user_id = $1 AND verdict_seq = $2 GROUP BY reason`, user, seq)
	require.NoError(h.t, err)
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var r string
		var n int
		require.NoError(h.t, rows.Scan(&r, &n))
		out[r] = n
	}
	require.NoError(h.t, rows.Err())
	return out
}

// roundEvents returns the reputation_events rows of users in round seq as "user reason delta" lines (append-only
// check: the same before and after a later round).
func (h *harness) roundEvents(seq int, users ...string) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT user_id || ' ' || reason || ' ' || delta FROM reputation_events
		WHERE user_id = ANY($1::bpchar[]) AND verdict_seq = $2 ORDER BY user_id, reason, ref_id`, users, seq)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(h.t, err)
	return out
}

// newEvidenceUsers returns n fresh human users.
func (h *harness) users(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = testenv.NewUser(h.t, h.pool, "human")
	}
	return out
}

// TestFR_RV_5_C5_NewEvidenceDuringObservation_Reopens_Integration: a provisional claim with only the evidence its panel
// judged is not reopened (and not listed by the scan); one new active item during the observation reopens it through
// the after-commit path: in_review, verdict and due_at cleared, verdict_seq unchanged, a new panel (round 2) of 3,
// claim.status_changed and review.panel_opened in the same transaction, no reputation written. Again: in_review, nothing.
func TestFR_RV_5_C5_NewEvidenceDuringObservation_Reopens_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	closed := h.clk.Now()
	due := closed.Add(observation)
	d := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "refuted"}, 2)
	ev := h.users(3)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	h.clk.Set(closed.Add(time.Hour))

	assert.Equal(t, SkipNoNewEvidence, h.reopen(d.claim).Skip, "the judged evidence does not reopen")
	cands, _, err := claim.ReopenCandidates(context.Background(), h.pool, h.clk.Now(), observation, 100000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.NotContains(t, cands, d.claim)

	h.evidenceAt(d.claim, ev[2], "refute", h.clk.Now())
	cands, _, err = claim.ReopenCandidates(context.Background(), h.pool, h.clk.Now(), observation, 100000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.Contains(t, cands, d.claim)

	h.svc.AfterEvidence(context.Background(), d.claim) // the createEvidence path
	st, verdict, dueAfter := h.state(d.claim)
	assert.Equal(t, "in_review", st)
	assert.Nil(t, verdict, "C5: the observation is aborted, no verdict while in review")
	assert.Nil(t, dueAfter)
	assert.Equal(t, 0, h.seq(d.claim), "C5 keeps verdict_seq")
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'open' AND round = 2`, d.claim))
	assert.Len(t, h.tasks(d.claim), 3)
	changed := h.events(d.claim, "claim.status_changed")
	require.Len(t, changed, 1)
	assert.Equal(t, map[string]any{"claim_id": d.claim, "from_status": "provisional", "to_status": "in_review",
		"verdict": nil, "verdict_seq": float64(0)}, changed[0])
	assert.Len(t, h.events(d.claim, "review.panel_opened"), 1)
	assert.Empty(t, h.events(d.claim, "reputation.settlement_requested"))
	for _, r := range d.reviewers {
		assert.Equal(t, -1, h.scoreIn("health", r), "C5 settles nothing")
	}

	assert.Equal(t, SkipState, h.reopen(d.claim).Skip, "in_review: nothing to reopen")
	assert.Equal(t, FinalSkipState, h.finalize(d.claim).Skip)
	assert.Len(t, h.events(d.claim, "review.panel_opened"), 1)
}

// TestFR_RV_5_C5_SuppressedWhileArbitrationOpen_Integration: while a review arbitration pauses the observation (C7,
// due_at NULL) new evidence is stored but does not reopen (CI-021) and the scan does not list the claim; after C8 the
// evidence stored during the pause still does not, a new item after the restart does.
func TestFR_RV_5_C5_SuppressedWhileArbitrationOpen_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	side := ArbitrationSide{svc: h.svc}
	closed := h.clk.Now()
	d := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "supported", "refuted"}, 2)
	ev := h.users(4)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	h.clk.Advance(time.Hour)
	h.evidenceAt(d.claim, ev[2], "refute", h.clk.Now())

	assert.Equal(t, SkipPaused, h.reopen(d.claim).Skip)
	st, _, _ := h.state(d.claim)
	assert.Equal(t, "provisional", st)
	assert.Equal(t, 3, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1 AND status = 'active'`, d.claim), "stored and shown")
	cands, _, err := claim.ReopenCandidates(context.Background(), h.pool, h.clk.Now(), observation, 100000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.NotContains(t, cands, d.claim)

	h.clk.Advance(time.Hour)
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		return side.ResumeObservation(context.Background(), tx, d.claim, h.clk.Now(), h.clk.Now())
	}))
	assert.Equal(t, SkipNoNewEvidence, h.reopen(d.claim).Skip, "evidence from the pause does not count after C8")

	h.clk.Advance(time.Minute)
	h.evidenceAt(d.claim, ev[3], "refute", h.clk.Now())
	res := h.reopen(d.claim)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.Equal(t, RuleC5, res.Rule)
}

// TestFR_RV_5_C5_FoldedOrTooFewReviewers_NothingWritten_Integration: a folded claim and a claim without 3 eligible
// reviewers stay provisional with nothing written; the scan reopens the second once reviewers exist.
func TestFR_RV_5_C5_FoldedOrTooFewReviewers_NothingWritten_Integration(t *testing.T) {
	h := newHarness(t, 0)
	closed := h.clk.Now()
	due := closed.Add(observation)
	mk := func() decided {
		d := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "insufficient"}, -1)
		ev := h.users(3)
		h.evidenceAt(d.claim, ev[0], "refute", closed.Add(-2*time.Hour))
		h.evidenceAt(d.claim, ev[1], "refute", closed.Add(-2*time.Hour))
		h.evidenceAt(d.claim, ev[2], "support", closed.Add(time.Hour))
		return d
	}
	folded := mk()
	h.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, folded.claim)
	h.clk.Set(closed.Add(2 * time.Hour))
	assert.Equal(t, SkipFolded, h.reopen(folded.claim).Skip)

	few := mk()
	own := []string{h.reviewer("health", 1), h.reviewer("health", 1), h.reviewer("health", 1)}
	threshold := h.aboveEveryone("health")
	svc := h.withParams(map[string]int64{KeyMinReputation: threshold})
	res, err := svc.Reopen(context.Background(), few.claim)
	require.NoError(t, err)
	assert.Equal(t, SkipFewCandidates, res.Skip)
	for _, c := range []string{folded.claim, few.claim} {
		st, v, du := h.state(c)
		assert.Equal(t, "provisional", st)
		require.NotNil(t, v)
		require.NotNil(t, du)
		assert.Empty(t, h.events(c, "claim.status_changed"))
		assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
	}

	h.raise("health", threshold, own...)
	res, err = svc.Reopen(context.Background(), few.claim)
	require.NoError(t, err)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.ElementsMatch(t, own, res.ReviewerIDs)
}

// TestFR_RV_5_C6_FinalNewEvidence_SettlesRoundThenNextRound_Integration: an item created at the final verdict's cut-off
// (due_at) does not reopen; one after it does: round 0 is settled on C6's transaction (+3 to the supporting authors,
// +2/−1 to the reviewers), the claim goes to in_review with verdict_seq 1, verdict and due_at cleared, claim.
// status_changed carries round 1. The late settlement request of round 0 is then superseded and writes nothing.
func TestFR_RV_5_C6_FinalNewEvidence_SettlesRoundThenNextRound_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	closed := h.clk.Now()
	due := closed.Add(observation)
	d := h.decidedClaim("final", "supported", &due, [3]string{"supported", "supported", "refuted"}, 2)
	ev := h.users(4)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[2], "refute", due) // at the cut-off: judged by round 0
	h.clk.Set(due.Add(time.Hour))
	assert.Equal(t, SkipNoNewEvidence, h.reopen(d.claim).Skip)

	h.evidenceAt(d.claim, ev[3], "refute", h.clk.Now())
	res := h.reopen(d.claim)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.Equal(t, RuleC6, res.Rule)
	st, verdict, dueAfter := h.state(d.claim)
	assert.Equal(t, "in_review", st)
	assert.Nil(t, verdict)
	assert.Nil(t, dueAfter)
	assert.Equal(t, 1, h.seq(d.claim))
	changed := h.events(d.claim, "claim.status_changed")
	require.Len(t, changed, 1)
	assert.Equal(t, map[string]any{"claim_id": d.claim, "from_status": "final", "to_status": "in_review",
		"verdict": nil, "verdict_seq": float64(1)}, changed[0])

	assert.Equal(t, 3, h.scoreIn("health", ev[0]), "round 0 settled by C6")
	assert.Equal(t, 3, h.scoreIn("health", ev[1]))
	assert.Equal(t, -1, h.scoreIn("health", ev[2]), "the other stance: nothing")
	assert.Equal(t, 2, h.scoreIn("health", d.reviewers[0]))
	assert.Equal(t, 2, h.scoreIn("health", d.reviewers[1]))
	assert.Equal(t, 0, h.scoreIn("health", d.reviewers[2]), "−1 at the floor")
	before := h.roundEvents(0, append(append([]string{}, ev...), d.reviewers...)...)
	require.Len(t, before, 5)

	out := h.settle(uuid.New(), d.claim, 0)
	assert.Equal(t, SettleSuperseded, out.Outcome)
	assert.Equal(t, before, h.roundEvents(0, append(append([]string{}, ev...), d.reviewers...)...))
	assert.Equal(t, SkipState, h.reopen(d.claim).Skip)
}

// TestFR_RV_5_C6_ConcurrentReopenAndSettlement_PoolOfTwo_Integration: 12 concurrent Reopen and 12 concurrent round-0
// settlements of one final claim with new evidence on a pool of 2 connections: one panel, verdict_seq 1 once, round
// 0's reputation written once.
func TestFR_RV_5_C6_ConcurrentReopenAndSettlement_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2)
	for range 3 {
		h.reviewer("health", 80)
	}
	closed := h.clk.Now()
	due := closed.Add(observation)
	d := h.decidedClaim("final", "supported", &due, [3]string{"supported", "supported", "supported"}, -1)
	ev := h.users(3)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	h.clk.Set(due.Add(time.Hour))
	h.evidenceAt(d.claim, ev[2], "refute", h.clk.Now())

	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				_, err = h.svc.Reopen(context.Background(), d.claim)
			} else {
				_, err = h.svc.Settle(context.Background(), GroupReputationSettler, uuid.New(), d.claim, 0)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, h.seq(d.claim))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'open'`, d.claim))
	assert.Len(t, h.events(d.claim, "review.panel_opened"), 1)
	for _, u := range append(append([]string{}, ev[:2]...), d.reviewers...) {
		assert.Len(t, h.roundEvents(0, u), 1, "user %s: one row of round 0", u)
	}
	assert.Equal(t, 3, h.scoreIn("health", ev[0]))
	assert.Equal(t, 2, h.scoreIn("health", d.reviewers[0]))
}

// overturned is a fixture: a claim whose round 0 (supported, panel [s, s, r], authors a1 a2 support and b refute
// before it) was final and settled, reopened by C6 with item n (refute) after its cut-off, and decided refuted in
// round 1 (panel [r, r, r]), now final with verdict_seq 1.
type overturned struct {
	claim                string
	a1, a2, b, n         string
	old, new             []string // reviewers of round 0 (ascending; old[2] voted refuted) and of round 1
	oldVotes, newVotesIn map[string]string
}

func (h *harness) overturnedClaim() overturned {
	h.t.Helper()
	ctx := context.Background()
	t0 := h.clk.Now()
	d := h.decidedClaim("final", "supported", nil, [3]string{"supported", "supported", "refuted"}, 2)
	u := h.users(4)
	o := overturned{claim: d.claim, a1: u[0], a2: u[1], b: u[2], n: u[3], old: d.reviewers, oldVotes: d.votes}
	h.evidenceAt(o.claim, o.a1, "support", t0.Add(-2*time.Hour))
	h.evidenceAt(o.claim, o.a2, "support", t0.Add(-2*time.Hour))
	h.evidenceAt(o.claim, o.b, "refute", t0.Add(-2*time.Hour))
	due0 := t0.Add(observation)
	h.evidenceAt(o.claim, o.n, "refute", due0.Add(time.Hour))
	h.evidenceAt(o.claim, o.a1, "refute", due0.Add(time.Hour)) // a1 changed sides: a negative and two positive rules
	// round 0 as C6 settled it: the claim was final at due0
	h.exec(`UPDATE claims SET due_at = $2 WHERE id = $1`, o.claim, due0)
	steps, err := account.LoadSteps(ctx, h.svc.Params)
	require.NoError(h.t, err)
	require.NoError(h.t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		_, err := h.svc.settleTx(ctx, tx, steps, o.claim, 0)
		return err
	}))
	// round 1: C6, a panel of three new reviewers deciding refuted, final at due1
	t1 := due0.Add(2 * time.Hour)
	due1 := t1.Add(observation)
	h.exec(`UPDATE claims SET verdict_seq = 1, verdict = 'refuted', due_at = $2 WHERE id = $1`, o.claim, due1)
	panel := ids.NewULID()
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, due_at, created_at, updated_at)
		VALUES ($1, $2, 'closed', 2, $3, $4, $4)`, panel, o.claim, t1.Add(72*time.Hour), t1.Add(-time.Hour))
	o.new = h.users(3)
	sortStrings(o.new)
	o.newVotesIn = map[string]string{}
	for _, r := range o.new {
		id := ids.NewULID()
		o.newVotesIn[r] = id
		h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', 'refuted', '固定数据的署名理由，十个字以上', $4)`, id, panel, r, t1)
	}
	h.clk.Set(due1.Add(time.Minute))
	return o
}

// everyone returns the users of o.
func (o overturned) everyone() []string {
	return append(append([]string{o.a1, o.a2, o.b, o.n}, o.old...), o.new...)
}

// expectOverturn checks the totals of a recomputed overturn: the old round's credits taken back (authors −3, agreed
// reviewers −2), n credited for overturning it (+3) and for supporting the new verdict (+3), b only for the latter,
// the dissenter of round 0 untouched, the new reviewers +2; every rule once in round 1.
func (h *harness) expectOverturn(o overturned) {
	h.t.Helper()
	want := map[string]int{o.a1: 6, o.a2: 0, o.b: 3, o.n: 6, o.old[0]: 0, o.old[1]: 0, o.old[2]: 0}
	for _, r := range o.new {
		want[r] = 2
	}
	for u, s := range want {
		assert.Equal(h.t, s, h.scoreIn("health", u), "score of %s", u)
	}
	assert.Equal(h.t, map[string]int{account.ReasonVerdictOverturnedAuthor: 1, account.ReasonEvidenceSupportedVerdict: 1,
		account.ReasonOverturnEvidenceAuthor: 1}, h.roundRows(o.a1, 1), "a1: 3 + 3 − 3 + 3, in that order per user")
	assert.Equal(h.t, map[string]int{account.ReasonVerdictOverturnedAuthor: 1}, h.roundRows(o.a2, 1))
	assert.Equal(h.t, map[string]int{account.ReasonEvidenceSupportedVerdict: 1}, h.roundRows(o.b, 1))
	assert.Equal(h.t, map[string]int{account.ReasonEvidenceSupportedVerdict: 1, account.ReasonOverturnEvidenceAuthor: 1}, h.roundRows(o.n, 1))
	assert.Equal(h.t, map[string]int{account.ReasonVerdictOverturnedReviewer: 1}, h.roundRows(o.old[0], 1))
	assert.Equal(h.t, map[string]int{account.ReasonVerdictOverturnedReviewer: 1}, h.roundRows(o.old[1], 1))
	assert.Empty(h.t, h.roundRows(o.old[2], 1), "the dissenter of round 0 voted against the overturned verdict")
	for _, r := range o.new {
		assert.Equal(h.t, map[string]int{account.ReasonReviewAgreed: 1}, h.roundRows(r, 1))
	}
}

// TestFR_RV_5_Overturn_NewEventsOldUntouched_Integration: C4 of the overturning round requests kind recompute; the
// production handler applies the round's rules and the overturn rules as new events of round 1, and round 0's events
// are exactly what they were. A redelivery is a duplicate, a second request for the key writes no row.
func TestFR_RV_5_Overturn_NewEventsOldUntouched_Integration(t *testing.T) {
	h := newHarness(t, 0)
	o := h.overturnedClaim()
	before := h.roundEvents(0, o.everyone()...)
	require.Len(t, before, 5, "round 0: a1 a2 +3, two reviewers +2, the dissenter −1 stored as 0")

	// C4 decides the kind: a fixture claim made provisional again ends its observation now
	_, _, due := h.state(o.claim)
	h.exec(`UPDATE claims SET verdict_state = 'provisional' WHERE id = $1`, o.claim)
	h.clk.Set(due.Add(time.Millisecond))
	require.True(t, h.finalize(o.claim).Finalized)
	req := h.events(o.claim, "reputation.settlement_requested")
	require.Len(t, req, 1)
	assert.Equal(t, map[string]any{"claim_id": o.claim, "verdict_seq": float64(1), "kind": "recompute"}, req[0])

	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload FROM outbox_events
		WHERE aggregate_id = $1 AND event_type = 'reputation.settlement_requested'`, o.claim).Scan(&raw))
	settler := &Settler{Svc: h.svc}
	rec := kafka.Record{Topic: TopicClaim, Value: raw}
	require.NoError(t, settler.Handle(context.Background(), rec))
	h.expectOverturn(o)
	assert.Equal(t, before, h.roundEvents(0, o.everyone()...), "old events never edited")

	require.NoError(t, settler.Handle(context.Background(), rec), "redelivery")
	res, err := h.svc.Recompute(context.Background(), GroupReputationSettler, uuid.New(), o.claim, 1)
	require.NoError(t, err)
	assert.Equal(t, SettleApplied, res.Outcome)
	for _, a := range res.Applied {
		assert.False(t, a.Applied, "a second request for (claim_id, 1) writes nothing")
	}
	h.expectOverturn(o)
}

// TestFR_RV_5_Recompute_StopsHalfwayAndResumes_SameTotals_Integration: a recompute killed after 3 users has applied
// those users only and marked nothing processed; the redelivered event finishes it, and the totals equal those of an
// identical claim recomputed in one go.
func TestFR_RV_5_Recompute_StopsHalfwayAndResumes_SameTotals_Integration(t *testing.T) {
	h := newHarness(t, 0)
	killed, straight := h.overturnedClaim(), h.overturnedClaim()

	crash := errors.New("worker killed")
	svc := *h.svc
	svc.afterBatch = func(done int) error {
		if done == 3 {
			return crash
		}
		return nil
	}
	event := uuid.New()
	_, err := svc.Recompute(context.Background(), GroupReputationSettler, event, killed.claim, 1)
	require.ErrorIs(t, err, crash)
	applied := 0
	for _, u := range killed.everyone() {
		if len(h.roundRows(u, 1)) > 0 {
			applied++
		}
	}
	assert.Equal(t, 3, applied, "three users' batches committed")
	assert.Zero(t, h.count(`SELECT count(*) FROM processed_events WHERE event_id = $1`, event))

	res, err := h.svc.Recompute(context.Background(), GroupReputationSettler, event, killed.claim, 1)
	require.NoError(t, err)
	assert.Equal(t, SettleApplied, res.Outcome)
	_, err = h.svc.Recompute(context.Background(), GroupReputationSettler, uuid.New(), straight.claim, 1)
	require.NoError(t, err)
	h.expectOverturn(killed)
	h.expectOverturn(straight)

	res, err = h.svc.Recompute(context.Background(), GroupReputationSettler, event, killed.claim, 1)
	require.NoError(t, err)
	assert.Equal(t, SettleDuplicate, res.Outcome)
}

// TestFR_RV_5_Recompute_Concurrent_PoolOfTwo_Integration: 12 recomputes of one round (outbox replays with their own
// event ids, and redeliveries of one) at once on a pool of 2 connections: every change once.
func TestFR_RV_5_Recompute_Concurrent_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2)
	o := h.overturnedClaim()
	shared := uuid.New()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := uuid.New()
			if i%3 == 0 {
				id = shared
			}
			_, err := h.svc.Recompute(context.Background(), GroupReputationSettler, id, o.claim, 1)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	h.expectOverturn(o)
}

// TestFR_RV_5_SameVerdictAgain_NoOverturn_Integration: a round that confirms the verdict of the round before is a plain
// settlement (kind settle): its own rules in round 1, no overturn rule.
func TestFR_RV_5_SameVerdictAgain_NoOverturn_Integration(t *testing.T) {
	h := newHarness(t, 0)
	o := h.overturnedClaim()
	h.exec(`UPDATE claims SET verdict = 'supported', verdict_state = 'provisional' WHERE id = $1`, o.claim)
	h.exec(`UPDATE review_votes SET decision = 'supported' WHERE id = ANY($1::bpchar[])`,
		[]string{o.newVotesIn[o.new[0]], o.newVotesIn[o.new[1]], o.newVotesIn[o.new[2]]})
	_, _, due := h.state(o.claim)
	h.clk.Set(due.Add(time.Millisecond))
	require.True(t, h.finalize(o.claim).Finalized)
	req := h.events(o.claim, "reputation.settlement_requested")
	require.Len(t, req, 1)
	assert.Equal(t, "settle", req[0]["kind"])
	out := h.settle(uuid.New(), o.claim, 1)
	assert.Equal(t, SettleApplied, out.Outcome)
	for _, a := range out.Applied {
		switch a.Reason {
		case account.ReasonVerdictOverturnedAuthor, account.ReasonVerdictOverturnedReviewer, account.ReasonOverturnEvidenceAuthor:
			t.Errorf("no overturn rule when the verdict stays: %+v", a)
		}
	}
	assert.Empty(t, h.roundRows(o.a1, 1), "a1 holds round 0's credit: not paid again (no farming by new items)")
	assert.Empty(t, h.roundRows(o.a2, 1))
	assert.Equal(t, 3, h.scoreIn("health", o.a1))
	assert.Empty(t, h.roundRows(o.n, 1), "refute: the other stance")
	for _, r := range o.new {
		assert.Equal(t, map[string]int{account.ReasonReviewAgreed: 1}, h.roundRows(r, 1), "a new panel's work is paid")
	}
}

// TestFR_RV_5_PreviousRound_AfterC9AndC3_Integration: round 0 made final by C9 (the dissenter's refuted, settled as
// such), followed by a C3 panel that decided nothing: previousRound names refuted, the dissenter as the only agreed
// vote, and the C9 panel (not the later C3 one) as the deciding panel.
func TestFR_RV_5_PreviousRound_AfterC9AndC3_Integration(t *testing.T) {
	h := newHarness(t, 0)
	due := h.clk.Now().Add(observation)
	d := h.decidedClaim("final", "refuted", &due, [3]string{"supported", "supported", "refuted"}, 2)
	steps, err := account.LoadSteps(context.Background(), h.svc.Params)
	require.NoError(t, err)
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := h.svc.settleTx(context.Background(), tx, steps, d.claim, 0)
		return err
	}))
	c3 := ids.NewULID()
	later := h.clk.Now().Add(2 * observation)
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, created_at, updated_at) VALUES ($1, $2, 'closed', 2, $3, $3)`,
		c3, d.claim, later)
	for i, dec := range []string{"supported", "refuted", "insufficient"} {
		h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', $4, '固定数据的署名理由，十个字以上', $5)`, ids.NewULID(), c3, h.users(1)[0], dec, later.Add(time.Duration(i)))
	}
	var prev PreviousRound
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		prev, err = h.svc.previousRound(context.Background(), tx, d.claim, 0)
		return err
	}))
	assert.Equal(t, "refuted", prev.Verdict)
	assert.Equal(t, []PanelVote{{ID: d.votes[d.reviewers[2]], ReviewerID: d.reviewers[2], Decision: "refuted"}}, prev.Agreed)
	assert.True(t, prev.DecidedAt.Before(later), "the C9 panel decided, not the C3 one")
}

// TestFR_RV_5_ReopenScan_SkipsLockedClaim_Integration: the scan takes the claim with SKIP LOCKED (§0 rule 3): while
// another transaction holds it, the scan skips it without waiting; Reopen outside the scan waits and reopens.
func TestFR_RV_5_ReopenScan_SkipsLockedClaim_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	closed := h.clk.Now()
	due := closed.Add(observation)
	d := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "supported"}, -1)
	ev := h.users(3)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[2], "refute", closed.Add(time.Hour))
	h.clk.Set(closed.Add(2 * time.Hour))

	ctx := context.Background()
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT 1 FROM claims WHERE id = $1 FOR NO KEY UPDATE`, d.claim)
	require.NoError(t, err)
	res, err := h.svc.reopen(ctx, d.claim, true)
	require.NoError(t, err)
	assert.Equal(t, SkipLocked, res.Skip)
	require.NoError(t, tx.Rollback(ctx))
	res, err = h.svc.reopen(ctx, d.claim, true)
	require.NoError(t, err)
	assert.Equal(t, RuleC5, res.Rule, res.Skip)
}

// TestFR_RV_5_ReopenScan_Integration: with the clock 400 days back (so only this test's claims qualify), one scan
// reopens a provisional claim with new evidence (C5) and a final one (C6), and skips a paused claim and a claim
// without new evidence.
func TestFR_RV_5_ReopenScan_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	h.clk.Set(h.clk.Now().Add(-400 * 24 * time.Hour))
	closed := h.clk.Now()
	due := closed.Add(observation)
	mk := func(state string, due *time.Time, late time.Time) string {
		d := h.decidedClaim(state, "supported", due, [3]string{"supported", "supported", "supported"}, -1)
		ev := h.users(3)
		h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
		h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
		if !late.IsZero() {
			h.evidenceAt(d.claim, ev[2], "refute", late)
		}
		return d.claim
	}
	c5 := mk("provisional", &due, closed.Add(time.Hour))
	c6 := mk("final", &due, due.Add(time.Hour))
	paused := mk("provisional", nil, closed.Add(time.Hour))
	quiet := mk("provisional", &due, time.Time{})
	h.clk.Set(due.Add(2 * time.Hour))

	res, err := h.svc.ScanReopen(context.Background(), 100000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, res.Reopened, 2)
	for c, want := range map[string]string{c5: "in_review", c6: "in_review", paused: "provisional", quiet: "provisional"} {
		st, _, _ := h.state(c)
		assert.Equal(t, want, st, "claim %s", c)
	}
	assert.Equal(t, 1, h.seq(c6))
	assert.Equal(t, 0, h.seq(c5))
}

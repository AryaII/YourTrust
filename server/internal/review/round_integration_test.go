//go:build integration

package review

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// CI-B-021 (4) and (8), migration 0014: every panel records its verdict round (review_panels.verdict_seq) and its
// close time (closed_at); the previous round's deciding panel, verdict and cut-off are read from the panels; the
// members of the panel whose verdict a new panel judges again are not drawn.

// panelRow is what a panel records about its round.
type panelRow struct {
	seq      *int32
	closedAt *time.Time
	status   string
}

func (h *harness) panelRow(panelID string) panelRow {
	h.t.Helper()
	var p panelRow
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT verdict_seq, closed_at, status FROM review_panels WHERE id = $1`, panelID).Scan(&p.seq, &p.closedAt, &p.status))
	return p
}

// members returns the reviewers of panelID, ascending.
func (h *harness) members(panelID string) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT reviewer_id FROM review_votes WHERE panel_id = $1 ORDER BY reviewer_id`, panelID)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(h.t, err)
	return out
}

// voteEach lets every reviewer of the claim's open panel vote decision.
func (h *harness) voteEach(claimID, decision string) {
	h.t.Helper()
	for r, task := range h.tasks(claimID) {
		w := h.vote(r, task, decision, "")
		require.Equal(h.t, 200, w.Code, w.Body.String())
	}
}

func (h *harness) prevRound(claimID string, seq int32) (PreviousRound, error) {
	h.t.Helper()
	var prev PreviousRound
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		prev, err = h.svc.previousRound(context.Background(), tx, claimID, seq)
		return err
	})
	return prev, err
}

// aboveReviewers is a review.min_reputation that no user with the reviewer switch on reaches now. These tests settle
// rounds (+2 to reviewers), so unlike aboveEveryone it ignores the users who cannot be drawn: the shared database
// keeps non-reviewers near the int32 limit from overflow tests, and a threshold above them would overflow.
func (h *harness) aboveReviewers(domain string) int64 {
	h.t.Helper()
	var top int64
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT COALESCE(max(r.score), 0) FROM user_domain_reputation r
		JOIN users u ON u.id = r.user_id WHERE r.domain = $1::text AND u.is_reviewer`, domain).Scan(&top))
	require.Less(h.t, top, int64(1<<30), "a reviewer in %s has a score near the int32 limit (a leftover of an older run)", domain)
	return top + 1
}

func without(all, drop []string) []string {
	skip := map[string]bool{}
	for _, d := range drop {
		skip[d] = true
	}
	var out []string
	for _, a := range all {
		if !skip[a] {
			out = append(out, a)
		}
	}
	return out
}

// TestFR_RV_5_PanelRoundAndExclusion_Integration: with six reviewers of the test's own (the only ones above the
// threshold), the whole path C1 → C2 → C5 → C2 → C4 → C6 → C2 → C4:
//   - C1's panel records verdict_seq 0 and no closed_at; the vote that closes it sets closed_at to that instant;
//   - C5's panel is drawn from the three others (the members of the panel whose verdict it re-examines are left out)
//     and records verdict_seq 0 (C5 keeps the round);
//   - C6's panel leaves out C5's panel (round 0's deciding panel), so it is C1's three again (only the previous
//     deciding panel is excluded), and records verdict_seq 1;
//   - round 1's C4 compares with round 0's verdict read from the panels: refuted against supported is kind recompute.
func TestFR_RV_5_PanelRoundAndExclusion_Integration(t *testing.T) {
	h := newHarness(t, 0)
	own := make([]string, 6)
	for i := range own {
		own[i] = h.reviewer("health", 1)
	}
	sortStrings(own)
	threshold := h.aboveReviewers("health")
	h.raise("health", threshold, own...)
	svc := h.withParams(map[string]int64{KeyMinReputation: threshold})

	c := testenv.NewClaim(t, h.pool, testenv.NewUser(t, h.pool, "human"), false).ID
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err := svc.Open(context.Background(), c)
	require.NoError(t, err)
	require.NotEmpty(t, res.PanelID, res.Skip)
	p1 := res.PanelID
	assert.Equal(t, panelRow{seq: ptrTo(int32(0)), status: "open"}, h.panelRow(p1))

	h.clk.Advance(time.Minute)
	closeAt := h.clk.Now()
	h.voteEach(c, "supported")
	row := h.panelRow(p1)
	assert.Equal(t, "closed", row.status)
	require.NotNil(t, row.closedAt)
	assert.True(t, closeAt.Equal(*row.closedAt), "closed_at is the instant of the closing vote: %v", row.closedAt)
	assert.EqualValues(t, 0, *row.seq)

	// C5: a new item during the observation; the three others form the panel
	h.clk.Advance(time.Hour)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err = svc.Reopen(context.Background(), c)
	require.NoError(t, err)
	require.Equal(t, RuleC5, res.Rule, res.Skip)
	p2 := res.PanelID
	assert.Equal(t, without(own, h.members(p1)), res.ReviewerIDs, "C5 leaves out the panel that made the verdict")
	assert.EqualValues(t, 0, *h.panelRow(p2).seq, "C5 keeps the round")
	h.voteEach(c, "supported")

	// C4, then C6 with an item after the cut-off
	_, _, due := h.state(c)
	h.clk.Set(due.Add(time.Minute))
	require.True(t, h.finalize(c).Finalized)
	h.clk.Advance(time.Minute)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err = svc.Reopen(context.Background(), c)
	require.NoError(t, err)
	require.Equal(t, RuleC6, res.Rule, res.Skip)
	p3 := res.PanelID
	assert.Equal(t, h.members(p1), res.ReviewerIDs, "C6 leaves out round 0's deciding panel only")
	assert.EqualValues(t, 1, *h.panelRow(p3).seq, "C6's panel belongs to round 1")

	// round 1 decides refuted: C4 reads round 0 (supported, panel p2) from the panels → kind recompute
	h.voteEach(c, "refuted")
	prev, err := h.prevRound(c, 0)
	require.NoError(t, err)
	assert.Equal(t, p2, prev.PanelID)
	assert.Equal(t, "supported", prev.Verdict)
	assert.Len(t, prev.Agreed, 3)
	assert.True(t, h.panelRow(p2).closedAt.Equal(prev.DecidedAt))
	_, _, due = h.state(c)
	h.clk.Set(due.Add(time.Minute))
	require.True(t, h.finalize(c).Finalized)
	req := h.events(c, "reputation.settlement_requested")
	require.Len(t, req, 2)
	assert.Equal(t, map[string]any{"claim_id": c, "verdict_seq": float64(1), "kind": "recompute"}, req[1])
}

// TestFR_RV_5_ExcludedMembers_TooFewReviewers_NothingWritten_Integration: with five own reviewers, C5 after a panel of
// three leaves two: nothing is written (the claim stays provisional, no panel, no event); one more eligible reviewer
// and the reopen goes through, without the old panel's members.
func TestFR_RV_5_ExcludedMembers_TooFewReviewers_NothingWritten_Integration(t *testing.T) {
	h := newHarness(t, 0)
	own := make([]string, 5)
	for i := range own {
		own[i] = h.reviewer("health", 1)
	}
	extra := h.reviewer("health", 1)
	threshold := h.aboveReviewers("health")
	h.raise("health", threshold, own...)
	svc := h.withParams(map[string]int64{KeyMinReputation: threshold})

	c := testenv.NewClaim(t, h.pool, testenv.NewUser(t, h.pool, "human"), false).ID
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err := svc.Open(context.Background(), c)
	require.NoError(t, err)
	require.NotEmpty(t, res.PanelID, res.Skip)
	p1 := res.PanelID
	h.voteEach(c, "refuted")
	h.clk.Advance(time.Hour)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	statusEvents := len(h.events(c, "claim.status_changed"))

	res, err = svc.Reopen(context.Background(), c)
	require.NoError(t, err)
	assert.Equal(t, SkipFewCandidates, res.Skip)
	assert.Equal(t, 2, res.Candidates, "five eligible minus the three of the reopened panel")
	st, v, du := h.state(c)
	assert.Equal(t, "provisional", st)
	require.NotNil(t, v)
	require.NotNil(t, du)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
	assert.Len(t, h.events(c, "claim.status_changed"), statusEvents)

	h.raise("health", threshold, extra)
	res, err = svc.Reopen(context.Background(), c)
	require.NoError(t, err)
	require.Equal(t, RuleC5, res.Rule, res.Skip)
	for _, m := range h.members(p1) {
		assert.NotContains(t, res.ReviewerIDs, m)
	}
	assert.Contains(t, res.ReviewerIDs, extra)
}

// TestFR_RV_5_PreviousRound_FromPanels_Integration: previousRound reads a round whose panels carry verdict_seq from
// the panels alone: the verdict its votes made (the dissenter's vote when C9 marked dissent_upheld_at, CI-B-026 (1)),
// the agreed votes, the cut-off from closed_at (not the vote times) and the panel id, with no settlement of that round
// in the ledger. Only a panel without verdict_seq (opened before migration 0014) reads the ledger; without a settled
// round it answers a permanent errSettlement. A deciding panel whose votes made no verdict is one too.
func TestFR_RV_5_PreviousRound_FromPanels_Integration(t *testing.T) {
	h := newHarness(t, 0)
	d := h.decidedClaim("final", "refuted", nil, [3]string{"refuted", "insufficient", "refuted"}, -1)
	cut := h.clk.Now().Add(3 * time.Minute)
	h.exec(`UPDATE review_panels SET verdict_seq = 0, closed_at = $2 WHERE id = $1`, d.panel, cut)
	prev, err := h.prevRound(d.claim, 0)
	require.NoError(t, err, "no ledger row is needed")
	assert.Equal(t, d.panel, prev.PanelID)
	assert.Equal(t, "refuted", prev.Verdict)
	assert.Equal(t, []PanelVote{
		{ID: d.votes[d.reviewers[0]], ReviewerID: d.reviewers[0], Decision: "refuted"},
		{ID: d.votes[d.reviewers[2]], ReviewerID: d.reviewers[2], Decision: "refuted"},
	}, prev.Agreed)
	assert.True(t, cut.Equal(prev.DecidedAt), "the cut-off is closed_at")

	_, err = h.prevRound(d.claim, 1)
	assert.True(t, errors.Is(err, errSettlement), "no panel and no settlement of round 1: %v", err)

	legacy := h.decidedClaim("final", "supported", nil, [3]string{"supported", "supported", "refuted"}, -1)
	_, err = h.prevRound(legacy.claim, 0)
	assert.True(t, errors.Is(err, errSettlement), "verdict_seq NULL reads the ledger, which has nothing: %v", err)

	// CI-B-026 (1): a deciding panel with a dissenter is read from the panel too, with no settlement in the ledger:
	// without dissent_upheld_at (no arbitration, or R4 dismissed it) the majority's verdict; with it (C9) the
	// dissenter's vote, and the dissenter's vote alone is agreed. The cut-off stays closed_at.
	dismissed := h.decidedClaim("final", "supported", nil, [3]string{"supported", "supported", "refuted"}, 2)
	h.exec(`UPDATE review_panels SET verdict_seq = 0, closed_at = $2 WHERE id = $1`, dismissed.panel, cut)
	prev, err = h.prevRound(dismissed.claim, 0)
	require.NoError(t, err, "a dissent panel no longer needs the ledger")
	assert.Equal(t, "supported", prev.Verdict, "not upheld: the majority's verdict")
	assert.Len(t, prev.Agreed, 2)

	upheld := h.decidedClaim("final", "refuted", nil, [3]string{"supported", "supported", "refuted"}, 2)
	h.exec(`UPDATE review_panels SET verdict_seq = 0, closed_at = $2, dissent_upheld_at = $3 WHERE id = $1`,
		upheld.panel, cut, cut.Add(time.Hour))
	prev, err = h.prevRound(upheld.claim, 0)
	require.NoError(t, err, "an upheld dissent needs no ledger either")
	assert.Equal(t, "refuted", prev.Verdict, "C9 upheld the dissent: the dissenter's vote, not the majority's")
	assert.Equal(t, upheld.panel, prev.PanelID)
	assert.Equal(t, []PanelVote{{ID: upheld.votes[upheld.reviewers[2]], ReviewerID: upheld.reviewers[2], Decision: "refuted"}},
		prev.Agreed)
	assert.True(t, cut.Equal(prev.DecidedAt), "the cut-off stays closed_at after C9 (CI-B-026 (1))")

	none := h.decidedClaim("final", "supported", nil, [3]string{"supported", "refuted", "insufficient"}, -1)
	h.exec(`UPDATE review_panels SET verdict_seq = 0 WHERE id = $1`, none.panel)
	_, err = h.prevRound(none.claim, 0)
	assert.True(t, errors.Is(err, errSettlement), "a deciding panel without a verdict: %v", err)
}

// TestFR_RV_5_ReopenCandidates_SplitHalvesPage_Integration: the reopen scan's two halves (CI-B-021 (9)) page as one
// list: provisional and final claims with interleaved due_at (two final claims on the same due_at), walked two at a
// time with the keyset cursor, come back each once, in (due_at, id) order, with the provisional half's window and the
// final half's cut-off still applied (a final claim whose only late item is in the future is not listed, nor a folded
// one). The clock is 500 days back, so only claims of this age qualify; other runs' claims are filtered out.
func TestFR_RV_5_ReopenCandidates_SplitHalvesPage_Integration(t *testing.T) {
	h := newHarness(t, 0)
	base := h.clk.Now().Add(-500 * 24 * time.Hour)
	now := base.Add(10 * observation)
	author := testenv.NewUser(t, h.pool, "human")
	mk := func(state string, due time.Time, late time.Time) string {
		c := testenv.NewClaim(t, h.pool, testenv.NewUser(t, h.pool, "human"), false).ID
		h.exec(`UPDATE claims SET verdict_state = $2, verdict = 'supported', due_at = $3 WHERE id = $1`, c, state, due)
		h.evidenceAt(c, author, "support", late)
		return c
	}
	var want []string
	for i := range 3 {
		due := base.Add(time.Duration(i+1) * observation)
		want = append(want, mk("provisional", due, due.Add(-time.Hour)), mk("final", due.Add(time.Minute), due.Add(2*time.Minute)))
	}
	same := base.Add(4 * observation)
	twinA, twinB := mk("final", same, same.Add(time.Hour)), mk("final", same, same.Add(time.Hour))
	if twinB < twinA {
		twinA, twinB = twinB, twinA
	}
	want = append(want, twinA, twinB)
	future := mk("final", base.Add(time.Hour), now.Add(time.Hour))
	folded := mk("final", base.Add(time.Hour), base.Add(2*time.Hour))
	h.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, folded)

	mine := map[string]bool{future: true, folded: true}
	for _, c := range want {
		mine[c] = true
	}
	var got []string
	var cursor claim.ObservationCursor
	for page := 0; ; page++ {
		require.Less(t, page, 100000, "the cursor must end")
		ids, next, err := claim.ReopenCandidates(context.Background(), h.pool, now, observation, 2, cursor)
		require.NoError(t, err)
		require.LessOrEqual(t, len(ids), 2)
		for _, id := range ids {
			if mine[id] {
				got = append(got, id)
			}
		}
		if next.ID == "" {
			break
		}
		cursor = next
	}
	assert.Equal(t, want, got)
}

// TestFR_RV_5_C1AfterC3InNextRound_ExcludesRoundNDecider_Integration: C1 → C2 → C4 → C6 → C3 → new item → C1. Round
// 1's C1 leaves out round 0's deciding panel (p1), not round 1's C3 panel (p2), and records verdict_seq 1; with one
// of p2 below the threshold nothing is written, and back above it the panel opens with p2's three.
func TestFR_RV_5_C1AfterC3InNextRound_ExcludesRoundNDecider_Integration(t *testing.T) {
	h := newHarness(t, 0)
	own := make([]string, 6)
	for i := range own {
		own[i] = h.reviewer("health", 1)
	}
	threshold := h.aboveReviewers("health")
	h.raise("health", threshold, own...)
	svc := h.withParams(map[string]int64{KeyMinReputation: threshold})
	ctx := context.Background()

	c := testenv.NewClaim(t, h.pool, testenv.NewUser(t, h.pool, "human"), false).ID
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err := svc.Open(ctx, c)
	require.NoError(t, err)
	require.NotEmpty(t, res.PanelID, res.Skip)
	p1 := res.PanelID
	h.voteEach(c, "supported")
	_, _, due := h.state(c)
	h.clk.Set(due.Add(time.Minute))
	require.True(t, h.finalize(c).Finalized)

	h.clk.Advance(time.Minute)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res, err = svc.Reopen(ctx, c)
	require.NoError(t, err)
	require.Equal(t, RuleC6, res.Rule, res.Skip)
	p2 := res.PanelID
	tasks := h.tasks(c)
	reviewers := make([]string, 0, 3)
	for r := range tasks {
		reviewers = append(reviewers, r)
	}
	sortStrings(reviewers)
	for i, d := range []string{"supported", "refuted", "insufficient"} { // C3
		w := h.vote(reviewers[i], tasks[reviewers[i]], d, "")
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	st, _, _ := h.state(c)
	require.Equal(t, "no_verdict", st)
	require.Equal(t, 1, h.seq(c))

	h.clk.Advance(time.Minute)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.exec(`UPDATE user_domain_reputation SET score = 1 WHERE user_id = $1 AND domain = 'health'`, reviewers[0])
	panels := h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c)
	res, err = svc.Open(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, SkipFewCandidates, res.Skip, "p1 excluded and one of p2 below the threshold: two left")
	assert.Equal(t, panels, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
	st, _, _ = h.state(c)
	assert.Equal(t, "no_verdict", st)

	h.exec(`UPDATE user_domain_reputation SET score = $2 WHERE user_id = $1 AND domain = 'health'`, reviewers[0], threshold)
	res, err = svc.Open(ctx, c)
	require.NoError(t, err)
	require.Equal(t, RuleC1, res.Rule, res.Skip)
	assert.Equal(t, h.members(p2), res.ReviewerIDs, "round 0's deciding panel is left out, round 1's C3 panel is not")
	for _, m := range h.members(p1) {
		assert.NotContains(t, res.ReviewerIDs, m)
	}
	assert.EqualValues(t, 1, *h.panelRow(res.PanelID).seq)
}

func ptrTo[T any](v T) *T { return &v }

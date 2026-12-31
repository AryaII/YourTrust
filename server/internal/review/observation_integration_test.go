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

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-RV-4: C4 (observation scan → final + reputation.settlement_requested), the reputation-settler (§8 once per
// (claim_id, verdict_seq)), and C7, C8, C9 with R2's facts for a1's arbitration interface.
//
// Most tests build their claim, panel and votes as fixtures with users of their own, so the reputation they settle
// never touches another test's users in the shared database. The one test that goes through real votes uses
// unanimous votes (+2 only). The scan test runs its clock 400 days in the past, so it only meets its own claims.

const observation = 48 * time.Hour

// decided is a fixture: a claim with a closed panel of three cast votes.
type decided struct {
	claim, panel string
	reviewers    []string          // ascending
	votes        map[string]string // reviewer → review_votes.id
}

// decidedClaim writes a claim in state with verdict and due, its closed panel (round 1) with the three decisions
// (reviewers ascending get them in order) and, when dissenter >= 0, R1's dissent fields for that reviewer.
func (h *harness) decidedClaim(state, verdict string, due *time.Time, decisions [3]string, dissenter int) decided {
	h.t.Helper()
	ctx := context.Background()
	creator := testenv.NewUser(h.t, h.pool, "human")
	c := testenv.NewClaim(h.t, h.pool, creator, false).ID
	h.exec(`UPDATE claims SET verdict_state = $2, verdict = $3, due_at = $4 WHERE id = $1`, c, state, verdict, due)
	d := decided{claim: c, panel: ids.NewULID(), votes: map[string]string{}}
	for range 3 {
		d.reviewers = append(d.reviewers, testenv.NewUser(h.t, h.pool, "human"))
	}
	sortStrings(d.reviewers)
	closedAt := h.clk.Now()
	var dr, dd any
	var until any
	if dissenter >= 0 {
		dr, dd, until = d.reviewers[dissenter], decisions[dissenter], closedAt.Add(24*time.Hour)
	}
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, due_at, dissent_reviewer_id, dissent_decision,
		dissent_until, created_at, updated_at) VALUES ($1, $2, 'closed', 1, $3, $4, $5, $6, $7, $7)`,
		d.panel, c, closedAt.Add(72*time.Hour), dr, dd, until, closedAt.Add(-time.Hour))
	for i, r := range d.reviewers {
		id := ids.NewULID()
		d.votes[r] = id
		_, err := h.pool.Exec(ctx, `INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', $4, '固定数据的署名理由，十个字以上', $5)`, id, d.panel, r, decisions[i], closedAt)
		require.NoError(h.t, err)
	}
	return d
}

// evidenceAt adds an active evidence item with stance by author on claimID, created at at.
func (h *harness) evidenceAt(claimID, author, stance string, at time.Time) string {
	h.t.Helper()
	id := ids.NewULID()
	h.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
		VALUES ($1, $2, $3, $4, '测试证据', $5, $6, $6)`, id, claimID, author, stance, "https://example.org/e/"+id, at)
	return id
}

func (h *harness) finalize(claimID string) FinalizeResult {
	h.t.Helper()
	res, err := h.svc.Finalize(context.Background(), claimID)
	require.NoError(h.t, err)
	return res
}

func (h *harness) settle(eventID uuid.UUID, claimID string, seq int32) SettleResult {
	h.t.Helper()
	res, err := h.svc.Settle(context.Background(), GroupReputationSettler, eventID, claimID, seq)
	require.NoError(h.t, err)
	return res
}

// repEvents returns reason → summed delta of user's reputation_events on claim-related refs, and the score in health.
func (h *harness) repOf(user string) (score int, events map[string]int) {
	h.t.Helper()
	ctx := context.Background()
	if err := h.pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = 'health'`,
		user).Scan(&score); errors.Is(err, pgx.ErrNoRows) {
		score = -1
	} else {
		require.NoError(h.t, err)
	}
	rows, err := h.pool.Query(ctx, `SELECT reason, count(*) FROM reputation_events WHERE user_id = $1 GROUP BY reason`, user)
	require.NoError(h.t, err)
	defer rows.Close()
	events = map[string]int{}
	for rows.Next() {
		var r string
		var n int
		require.NoError(h.t, rows.Scan(&r, &n))
		events[r] = n
	}
	require.NoError(h.t, rows.Err())
	return score, events
}

// TestFR_RV_4_ObservationEnds_FinalAndSettlementRequested_Integration: through real votes (unanimous), the claim is
// provisional with due_at = closing + 48 h; 1 ms before it C4 does nothing, 1 ms after it the claim is final with the
// same verdict and due_at, claim.status_changed (provisional → final) and one reputation.settlement_requested
// (claim_id, verdict_seq 0, settle) are written; running C4 again changes nothing. The settlement then gives each
// reviewer +2 once.
func TestFR_RV_4_ObservationEnds_FinalAndSettlementRequested_Integration(t *testing.T) {
	h := newHarness(t, 0)
	// Only this test's three reviewers are eligible (a threshold nobody else reaches), so the reputation it settles
	// never lands on another test's users.
	// education, not health: the shared database holds leftover health scores near the int32 limit.
	own := []string{h.reviewer("education", 80), h.reviewer("education", 80), h.reviewer("education", 80)}
	threshold := h.aboveEveryone("education")
	h.raise("education", threshold, own...)
	c, _ := h.claim()
	h.exec(`UPDATE claims SET domain = 'education' WHERE id = $1`, c)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	opened, err := h.withParams(map[string]int64{KeyMinReputation: threshold}).Open(context.Background(), c)
	require.NoError(t, err)
	require.ElementsMatch(t, own, opened.ReviewerIDs, "skip %q", opened.Skip)
	tasks := h.tasks(c)
	h.voteAll(tasks, "supported", "supported", "supported")
	_, _, due := h.state(c)
	require.NotNil(t, due)
	closedAt := h.clk.Now()

	h.clk.Set(closedAt.Add(observation - time.Millisecond))
	assert.Equal(t, FinalSkipNotDue, h.finalize(c).Skip)
	st, _, _ := h.state(c)
	require.Equal(t, "provisional", st)

	h.clk.Set(closedAt.Add(observation + time.Millisecond))
	res := h.finalize(c)
	require.True(t, res.Finalized, res.Skip)
	st, verdict, dueAfter := h.state(c)
	assert.Equal(t, "final", st)
	require.NotNil(t, verdict)
	assert.Equal(t, "supported", *verdict)
	require.NotNil(t, dueAfter)
	assert.True(t, due.Equal(*dueAfter), "due_at stays: the cut-off of the settled evidence")
	changed := h.events(c, "claim.status_changed")
	require.Len(t, changed, 3)
	assert.Equal(t, map[string]any{"claim_id": c, "from_status": "provisional", "to_status": "final",
		"verdict": "supported", "verdict_seq": float64(0)}, changed[2])
	req := h.events(c, "reputation.settlement_requested")
	require.Len(t, req, 1)
	assert.Equal(t, map[string]any{"claim_id": c, "verdict_seq": float64(0), "kind": "settle"}, req[0])

	assert.Equal(t, FinalSkipState, h.finalize(c).Skip, "final: C4 never again")
	assert.Len(t, h.events(c, "reputation.settlement_requested"), 1)

	scoreIn := func(u string) int {
		return h.count(`SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = 'education'`, u)
	}
	before := map[string]int{}
	for r := range tasks {
		before[r] = scoreIn(r)
	}
	out := h.settle(uuid.New(), c, 0)
	assert.Equal(t, SettleApplied, out.Outcome)
	for r := range tasks {
		_, ev := h.repOf(r)
		assert.Equal(t, before[r]+2, scoreIn(r), "reviewer %s agreed: +2", r)
		assert.Equal(t, 1, ev["review_agreed"])
	}
	h.settle(uuid.New(), c, 0) // a second request for the same round
	for r := range tasks {
		assert.Equal(t, before[r]+2, scoreIn(r), "once per (claim_id, verdict_seq)")
	}
}

// TestFR_RV_4_PausedClaimIsSkipped_Integration: due_at NULL (an open review arbitration, C7) is never listed by the
// scan and Finalize skips it, however late it is.
func TestFR_RV_4_PausedClaimIsSkipped_Integration(t *testing.T) {
	h := newHarness(t, 0)
	d := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "supported", "refuted"}, 2)
	h.clk.Advance(365 * 24 * time.Hour)
	ids, _, err := claim.ObservationDue(context.Background(), h.pool, h.clk.Now(), 10000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.NotContains(t, ids, d.claim)
	assert.Equal(t, FinalSkipPaused, h.finalize(d.claim).Skip)
	st, _, _ := h.state(d.claim)
	assert.Equal(t, "provisional", st)
	assert.Empty(t, h.events(d.claim, "reputation.settlement_requested"))
}

// TestFR_RV_4_NewEvidenceDuringObservation_Integration: an active item created during the current observation stops
// C4 (C5 reopens the review instead); a folded one does not, and neither does one created before the observation
// started (stored while an arbitration paused it, CI-021).
func TestFR_RV_4_NewEvidenceDuringObservation_Integration(t *testing.T) {
	h := newHarness(t, 0)
	start := h.clk.Now()
	due := start.Add(observation)
	author := testenv.NewUser(t, h.pool, "human")

	d := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "supported"}, -1)
	h.evidenceAt(d.claim, author, "support", start.Add(-time.Hour)) // before the observation started
	folded := h.evidenceAt(d.claim, author, "refute", start.Add(time.Hour))
	h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, folded)
	h.clk.Set(due.Add(time.Millisecond))
	assert.True(t, h.finalize(d.claim).Finalized, "old and folded evidence do not stop C4")

	h.clk.Set(start)
	e := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "supported"}, -1)
	h.evidenceAt(e.claim, author, "refute", start.Add(time.Hour))
	h.clk.Set(due.Add(time.Millisecond))
	assert.Equal(t, FinalSkipNewEvidence, h.finalize(e.claim).Skip)
	st, _, _ := h.state(e.claim)
	assert.Equal(t, "provisional", st)
	assert.Empty(t, h.events(e.claim, "reputation.settlement_requested"))

	// An item after the end of the observation, before the scan ran: C4 still finalizes, and the item is not settled.
	h.clk.Set(start)
	late := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "supported"}, -1)
	lateAuthor := testenv.NewUser(t, h.pool, "human")
	h.evidenceAt(late.claim, lateAuthor, "support", due.Add(time.Millisecond))
	h.clk.Set(due.Add(time.Minute))
	require.True(t, h.finalize(late.claim).Finalized, "evidence after due_at does not stop C4")
	h.settle(uuid.New(), late.claim, 0)
	score, ev := h.repOf(lateAuthor)
	assert.Equal(t, -1, score, "evidence after the cut-off is not settled")
	assert.Empty(t, ev)
}

// TestFR_RV_4_PoolOfTwo_TwelveConcurrentFinalize_Integration: 12 concurrent C4 attempts on one claim over 2
// connections finalize it once: one claim.status_changed to final and one settlement request.
func TestFR_RV_4_PoolOfTwo_TwelveConcurrentFinalize_Integration(t *testing.T) {
	h := newHarness(t, 2)
	due := h.clk.Now().Add(observation)
	d := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "insufficient"}, -1)
	h.clk.Set(due)
	var wg sync.WaitGroup
	results := make(chan FinalizeResult, 12)
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := h.svc.Finalize(context.Background(), d.claim)
			errs <- err
			results <- res
		}()
	}
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		require.NoError(t, err)
	}
	finalized := 0
	for r := range results {
		if r.Finalized {
			finalized++
		} else {
			assert.Contains(t, []string{FinalSkipLocked, FinalSkipState}, r.Skip)
		}
	}
	assert.Equal(t, 1, finalized)
	st, _, _ := h.state(d.claim)
	assert.Equal(t, "final", st)
	assert.Len(t, h.events(d.claim, "reputation.settlement_requested"), 1)
	assert.Len(t, h.events(d.claim, "claim.status_changed"), 1)
}

// TestFR_RV_4_Scan_Integration: the scan finalizes the claims whose observation ended, skips the paused one and the
// one not due yet, and two scans at once write one settlement request per claim. The clock runs 400 days in the past.
func TestFR_RV_4_Scan_Integration(t *testing.T) {
	h := newHarness(t, 4)
	h.clk.Set(time.Now().UTC().Add(-400 * 24 * time.Hour).Truncate(time.Millisecond))
	due := h.clk.Now().Add(observation)
	later := due.Add(time.Hour)
	votes := [3]string{"supported", "supported", "supported"}
	a := h.decidedClaim("provisional", "supported", &due, votes, -1)
	b := h.decidedClaim("provisional", "supported", &due, votes, -1)
	paused := h.decidedClaim("provisional", "supported", nil, votes, -1)
	notDue := h.decidedClaim("provisional", "supported", &later, votes, -1)
	h.clk.Set(due.Add(time.Minute))

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cursor := claim.ObservationCursor{}
			for {
				res, err := h.svc.ScanObservation(context.Background(), 1, cursor)
				assert.NoError(t, err)
				if err != nil || res.Next.ID == "" {
					return
				}
				cursor = res.Next
			}
		}()
	}
	wg.Wait()
	for _, c := range []string{a.claim, b.claim} {
		st, _, _ := h.state(c)
		assert.Equal(t, "final", st)
		assert.Len(t, h.events(c, "reputation.settlement_requested"), 1, "claim %s", c)
	}
	for _, c := range []string{paused.claim, notDue.claim} {
		st, _, _ := h.state(c)
		assert.Equal(t, "provisional", st)
		assert.Empty(t, h.events(c, "reputation.settlement_requested"))
	}
}

// TestFR_RV_4_Settle_Rules_Integration: §8 at C4 for a supported verdict. Evidence: A supports twice (+3 once, per
// author), B refutes (nothing), C's supporting item is folded (nothing), D supports after the observation ended (after
// the cut-off: nothing). Reviewers: two supported (+2 each), one refuted (−1, recorded as the applied 0 at score 0),
// and a recused one (nothing). Every event carries verdict_seq 0 and the ref of its rule.
func TestFR_RV_4_Settle_Rules_Integration(t *testing.T) {
	h := newHarness(t, 0)
	start := h.clk.Now()
	due := start.Add(observation)
	d := h.decidedClaim("final", "supported", &due, [3]string{"supported", "refuted", "supported"}, 1)
	recused := testenv.NewUser(t, h.pool, "human")
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status) VALUES ($1, $2, $3, 'recused')`,
		ids.NewULID(), d.panel, recused)
	A, B, C, D := testenv.NewUser(t, h.pool, "human"), testenv.NewUser(t, h.pool, "human"),
		testenv.NewUser(t, h.pool, "human"), testenv.NewUser(t, h.pool, "human")
	h.evidenceAt(d.claim, A, "support", start.Add(-2*time.Hour))
	h.evidenceAt(d.claim, A, "support", start.Add(-time.Hour))
	h.evidenceAt(d.claim, B, "refute", start.Add(-time.Hour))
	f := h.evidenceAt(d.claim, C, "support", start.Add(-time.Hour))
	h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, f)
	h.evidenceAt(d.claim, D, "support", due.Add(time.Second))

	res := h.settle(uuid.New(), d.claim, 0)
	require.Equal(t, SettleApplied, res.Outcome)
	scoreA, evA := h.repOf(A)
	assert.Equal(t, 3, scoreA)
	assert.Equal(t, map[string]int{"evidence_supported_verdict": 1}, evA)
	for _, u := range []string{B, C, D, recused} {
		score, ev := h.repOf(u)
		assert.Equal(t, -1, score, "user %s untouched", u)
		assert.Empty(t, ev)
	}
	r := d.reviewers
	for _, i := range []int{0, 2} {
		score, ev := h.repOf(r[i])
		assert.Equal(t, 2, score)
		assert.Equal(t, map[string]int{"review_agreed": 1}, ev)
	}
	score, ev := h.repOf(r[1])
	assert.Equal(t, 0, score, "−1 at 0 applies 0 (floor)")
	assert.Equal(t, map[string]int{"review_disagreed": 1}, ev)

	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reputation_events WHERE user_id = $1 AND ref_type = 'claim'
		AND ref_id = $2 AND verdict_seq = 0 AND delta = 3 AND domain = 'health'`, A, d.claim))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reputation_events WHERE user_id = $1 AND ref_type = 'review_vote'
		AND ref_id = $2 AND verdict_seq = 0 AND delta = 2`, r[0], d.votes[r[0]]))
}

// TestFR_RV_4_Settle_ReplayAndSameKey_Integration: the same event again is a duplicate (processed_events); another
// event with the same (claim_id, verdict_seq) writes no reputation row; the scores stay.
func TestFR_RV_4_Settle_ReplayAndSameKey_Integration(t *testing.T) {
	h := newHarness(t, 0)
	due := h.clk.Now()
	d := h.decidedClaim("final", "refuted", &due, [3]string{"refuted", "refuted", "refuted"}, -1)
	author := testenv.NewUser(t, h.pool, "human")
	h.evidenceAt(d.claim, author, "refute", due.Add(-time.Hour))
	ev := uuid.New()
	first := h.settle(ev, d.claim, 0)
	require.Equal(t, SettleApplied, first.Outcome)
	rows := h.count(`SELECT count(*) FROM reputation_events WHERE ref_id = $1 OR ref_id = ANY($2::bpchar[])`,
		d.claim, []string{d.votes[d.reviewers[0]], d.votes[d.reviewers[1]], d.votes[d.reviewers[2]]})
	require.Equal(t, 4, rows)

	assert.Equal(t, SettleDuplicate, h.settle(ev, d.claim, 0).Outcome, "replay of the same event")
	again := h.settle(uuid.New(), d.claim, 0)
	assert.Equal(t, SettleApplied, again.Outcome)
	for _, a := range again.Applied {
		assert.False(t, a.Applied, "same key: nothing new")
	}
	assert.Equal(t, rows, h.count(`SELECT count(*) FROM reputation_events WHERE ref_id = $1 OR ref_id = ANY($2::bpchar[])`,
		d.claim, []string{d.votes[d.reviewers[0]], d.votes[d.reviewers[1]], d.votes[d.reviewers[2]]}))
	score, _ := h.repOf(author)
	assert.Equal(t, 3, score)
}

// TestFR_RV_4_Settle_PoolOfTwoTwelveConcurrent_Integration: 12 settlements of one round at once over 2 connections
// (6 deliveries of one event, 6 other events with the same key) apply each change once.
func TestFR_RV_4_Settle_PoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	h := newHarness(t, 2)
	due := h.clk.Now()
	d := h.decidedClaim("final", "supported", &due, [3]string{"supported", "supported", "refuted"}, 2)
	author := testenv.NewUser(t, h.pool, "human")
	h.evidenceAt(d.claim, author, "support", due.Add(-time.Hour))
	same := uuid.New()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := same
			if i%2 == 1 {
				ev = uuid.New()
			}
			_, err := h.svc.Settle(context.Background(), GroupReputationSettler, ev, d.claim, 0)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	score, ev := h.repOf(author)
	assert.Equal(t, 3, score)
	assert.Equal(t, 1, ev["evidence_supported_verdict"])
	for i, want := range []int{2, 2, 0} {
		score, ev := h.repOf(d.reviewers[i])
		assert.Equal(t, want, score)
		assert.Equal(t, 1, ev["review_agreed"]+ev["review_disagreed"])
	}
}

// TestFR_RV_4_Settle_RefusesWhatCannotBeSettled_Integration: an unknown claim, a round the claim never reached and a
// claim that is not final are dead letters (errSettlement, nothing written, the event not marked); a round older than
// the claim's is superseded (C6 settled it) and writes nothing.
func TestFR_RV_4_Settle_RefusesWhatCannotBeSettled_Integration(t *testing.T) {
	h := newHarness(t, 0)
	due := h.clk.Now()
	votes := [3]string{"supported", "supported", "supported"}
	prov := h.decidedClaim("provisional", "supported", &due, votes, -1)
	final := h.decidedClaim("final", "supported", &due, votes, -1)
	for name, tc := range map[string]struct {
		claim string
		seq   int32
	}{
		"unknown claim": {ids.NewULID(), 0},
		"future round":  {final.claim, 1},
		"not final":     {prov.claim, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ev := uuid.New()
			_, err := h.svc.Settle(context.Background(), GroupReputationSettler, ev, tc.claim, tc.seq)
			require.ErrorIs(t, err, errSettlement)
			assert.Equal(t, 0, h.count(`SELECT count(*) FROM processed_events WHERE event_id = $1`, ev))
		})
	}
	assert.Equal(t, 0, h.count(`SELECT count(*) FROM reputation_events WHERE ref_id = ANY($1::bpchar[])`,
		[]string{prov.claim, final.claim}))

	h.exec(`UPDATE claims SET verdict_state = 'in_review', verdict_seq = 1 WHERE id = $1`, final.claim)
	res := h.settle(uuid.New(), final.claim, 0)
	assert.Equal(t, SettleSuperseded, res.Outcome)
	assert.Empty(t, res.Applied)
}

// ── C7, C8, C9 and R2's facts (the claim side of FR-RV-8) ──

// TestFR_RV_4_ArbitrationPausesAndRestartsObservation_Integration: C7 sets due_at NULL (C4 skips the claim however
// late), C8 restarts 48 h from the close (1 ms before: not due; after: final with the unchanged verdict). Neither
// writes an event; both bump version. On a claim that is not provisional both are a conflict and write nothing.
func TestFR_RV_4_ArbitrationPausesAndRestartsObservation_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	due := h.clk.Now().Add(observation)
	d := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "refuted"}, 2)
	inTx := func(f func(tx pgx.Tx) error) error { return db.InTx(context.Background(), h.pool, f) }
	version := func() int { return h.count(`SELECT version FROM claims WHERE id = $1`, d.claim) }

	v0 := version()
	require.NoError(t, inTx(func(tx pgx.Tx) error { return side.PauseObservation(context.Background(), tx, d.claim) }))
	_, _, paused := h.state(d.claim)
	assert.Nil(t, paused)
	assert.Equal(t, v0+1, version())
	h.clk.Set(due.Add(24 * time.Hour))
	assert.Equal(t, FinalSkipPaused, h.finalize(d.claim).Skip)

	closeAt := h.clk.Now()
	require.NoError(t, inTx(func(tx pgx.Tx) error {
		return side.ResumeObservation(context.Background(), tx, d.claim, closeAt, closeAt)
	}))
	_, verdict, restarted := h.state(d.claim)
	require.NotNil(t, restarted)
	assert.True(t, closeAt.Add(observation).Equal(*restarted))
	assert.Equal(t, "supported", *verdict, "C8: the verdict stays")
	assert.Equal(t, v0+2, version())
	assert.Empty(t, h.events(d.claim, "claim.status_changed"), "C7 and C8 write no event")

	h.clk.Set(restarted.Add(-time.Millisecond))
	assert.Equal(t, FinalSkipNotDue, h.finalize(d.claim).Skip)
	h.clk.Set(restarted.Add(time.Millisecond))
	require.True(t, h.finalize(d.claim).Finalized)

	refusedFinal := failures(MachineClaim, "final", "provisional")
	defer func() {
		assert.Equal(t, refusedFinal+3, failures(MachineClaim, "final", "provisional"), "C7, C8, C9 each counted once (CI-A-033)")
	}()
	for name, f := range map[string]func(tx pgx.Tx) error{
		"pause": func(tx pgx.Tx) error { return side.PauseObservation(context.Background(), tx, d.claim) },
		"resume": func(tx pgx.Tx) error {
			return side.ResumeObservation(context.Background(), tx, d.claim, h.clk.Now(), h.clk.Now())
		},
		"flip": func(tx pgx.Tx) error {
			return side.FlipVerdict(context.Background(), tx, d.panel, h.clk.Now(), h.clk.Now())
		},
	} {
		v := version()
		err := inTx(f)
		assert.ErrorIs(t, err, claim.ErrVerdictConflict, name)
		assert.Equal(t, v, version(), "%s on a final claim writes nothing", name)
	}
}

// TestFR_RV_4_FlipVerdict_SettlesTheDissentersVote_Integration: C9 sets the verdict to the dissenter's own vote, due_at
// = now + 48 h, keeps verdict_seq, writes claim.status_changed (provisional → provisional); the settlement after C4
// then rewards the dissenter (+2) and gives the two others −1 (applied 0 at score 0). A panel that is not the claim's
// newest closed panel cannot be flipped.
func TestFR_RV_4_FlipVerdict_SettlesTheDissentersVote_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	d := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "refuted", "supported"}, 1)
	ctx := context.Background()
	now := h.clk.Now()
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return side.FlipVerdict(ctx, tx, d.panel, now, now) }))
	st, verdict, due := h.state(d.claim)
	assert.Equal(t, "provisional", st)
	assert.Equal(t, "refuted", *verdict)
	require.NotNil(t, due)
	assert.True(t, now.Add(observation).Equal(*due))
	changed := h.events(d.claim, "claim.status_changed")
	require.Len(t, changed, 1)
	assert.Equal(t, map[string]any{"claim_id": d.claim, "from_status": "provisional", "to_status": "provisional",
		"verdict": "refuted", "verdict_seq": float64(0)}, changed[0])

	h.clk.Set(due.Add(time.Millisecond))
	require.True(t, h.finalize(d.claim).Finalized)
	h.settle(uuid.New(), d.claim, 0)
	score, ev := h.repOf(d.reviewers[1])
	assert.Equal(t, 2, score, "the dissenter agreed with the final verdict")
	assert.Equal(t, 1, ev["review_agreed"])
	for _, i := range []int{0, 2} {
		_, ev := h.repOf(d.reviewers[i])
		assert.Equal(t, 1, ev["review_disagreed"])
	}

	older := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "refuted", "supported"}, 1)
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, created_at, updated_at) VALUES ($1, $2, 'closed', 2, $3, $3)`,
		ids.NewULID(), older.claim, h.clk.Now())
	notNewest := failures(MachineClaim, "provisional", "provisional")
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return side.FlipVerdict(ctx, tx, older.panel, h.clk.Now(), h.clk.Now()) })
	assert.ErrorIs(t, err, claim.ErrVerdictConflict, "not the newest closed panel")
	assert.Equal(t, notNewest, failures(MachineClaim, "provisional", "provisional"), "a panel refusal is not a claim state: not counted")
	_, v, _ := h.state(older.claim)
	assert.Equal(t, "supported", *v)
	assert.Nil(t, h.upheldAt(older.panel), "a refused flip marks nothing")
}

// upheldAt reads review_panels.dissent_upheld_at (CI-B-026 (1)).
func (h *harness) upheldAt(panelID string) *time.Time {
	h.t.Helper()
	var at *time.Time
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT dissent_upheld_at FROM review_panels WHERE id = $1`, panelID).Scan(&at))
	return at
}

// TestFR_RV_4_FlipVerdict_MarksDissentUpheld_Integration (CI-B-026 (1)): C9 writes review_panels.dissent_upheld_at on
// its transaction, with the time it flipped; a second flip of the same panel (still the newest closed one, still
// provisional) keeps the first time; a dismissed dissent (no flip) leaves it NULL, and previousRound then reads each
// panel's verdict from the panel alone.
func TestFR_RV_4_FlipVerdict_MarksDissentUpheld_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	ctx := context.Background()
	d := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "refuted", "supported"}, 1)
	assert.Nil(t, h.upheldAt(d.panel), "not upheld before C9")
	first := h.clk.Now().Truncate(time.Microsecond)
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return side.FlipVerdict(ctx, tx, d.panel, first, first) }))
	at := h.upheldAt(d.panel)
	require.NotNil(t, at)
	assert.True(t, first.Equal(*at), "the flip time: %v", *at)

	later := first.Add(time.Hour)
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return side.FlipVerdict(ctx, tx, d.panel, later, later) }))
	assert.True(t, first.Equal(*h.upheldAt(d.panel)), "a repeated flip keeps the first time")

	rolledBack := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "refuted", "supported"}, 1)
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if err := side.FlipVerdict(ctx, tx, rolledBack.panel, first, first); err != nil {
			return err
		}
		return errors.New("caller fails after C9")
	})
	require.Error(t, err)
	assert.Nil(t, h.upheldAt(rolledBack.panel), "the mark is on the caller's transaction: rolled back with it")
}

// TestFR_RV_4_DissentFacts_Integration: R2's facts: the dissenter, the vote, the window, whether the panel is the
// newest closed one, provisional, the creator and the panel's members (recused ones too); an unknown or open panel is
// ErrPanelNotFound.
func TestFR_RV_4_DissentFacts_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	ctx := context.Background()
	due := h.clk.Now().Add(observation)
	d := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "supported"}, 2)
	var creator string
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT creator_id FROM claims WHERE id = $1`, d.claim).Scan(&creator))
	var f DissentFacts
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		f, err = side.DissentFacts(ctx, tx, d.panel)
		return err
	}))
	assert.Equal(t, d.claim, f.ClaimID)
	require.NotNil(t, f.DissenterID)
	assert.Equal(t, d.reviewers[2], *f.DissenterID)
	assert.Equal(t, "supported", *f.Decision)
	require.NotNil(t, f.DissentUntil)
	assert.True(t, f.IsLatestClosedPanel)
	assert.True(t, f.Provisional)
	assert.Equal(t, creator, f.ClaimCreatorID)
	assert.Equal(t, d.reviewers, f.PanelReviewerIDs)

	open := ids.NewULID()
	h.exec(`UPDATE claims SET verdict_state = 'in_review', verdict = NULL, due_at = NULL WHERE id = $1`, d.claim)
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round) VALUES ($1, $2, 'open', 2)`, open, d.claim)
	for _, p := range []string{open, ids.NewULID()} {
		err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error { _, err := side.DissentFacts(ctx, tx, p); return err })
		assert.ErrorIs(t, err, ErrPanelNotFound)
	}
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		f, err = side.DissentFacts(ctx, tx, d.panel)
		return err
	}))
	assert.False(t, f.Provisional)
}

// TestFR_RV_4_PoolOfTwo_PauseRacesFinalize_Integration: 6 pauses (C7) and 6 C4 attempts at once on one due claim over
// 2 connections: either the claim is final and every pause is a conflict, or it is paused and C4 skipped; never
// both, and at most one settlement request.
func TestFR_RV_4_PoolOfTwo_PauseRacesFinalize_Integration(t *testing.T) {
	for round := range 4 {
		h := newHarness(t, 2)
		side := ArbitrationSide{svc: h.svc}
		due := h.clk.Now().Add(observation)
		d := h.decidedClaim("provisional", "supported", &due, [3]string{"supported", "supported", "refuted"}, 2)
		h.clk.Set(due.Add(time.Second))
		var wg sync.WaitGroup
		var mu sync.Mutex
		paused, finalized := 0, 0
		for i := range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx := context.Background()
				if i%2 == 0 {
					err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return side.PauseObservation(ctx, tx, d.claim) })
					if err == nil {
						mu.Lock()
						paused++
						mu.Unlock()
					} else {
						assert.ErrorIs(t, err, claim.ErrVerdictConflict)
					}
					return
				}
				res, err := h.svc.Finalize(ctx, d.claim)
				assert.NoError(t, err)
				if res.Finalized {
					mu.Lock()
					finalized++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		st, _, dueNow := h.state(d.claim)
		reqs := len(h.events(d.claim, "reputation.settlement_requested"))
		if finalized == 1 {
			assert.Equal(t, "final", st, "round %d", round)
			assert.Equal(t, 1, reqs)
		} else {
			assert.Equal(t, 0, finalized, "round %d", round)
			assert.Equal(t, "provisional", st)
			assert.Nil(t, dueNow)
			assert.Positive(t, paused)
			assert.Equal(t, 0, reqs)
		}
	}
}

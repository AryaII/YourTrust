//go:build integration

package review

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// ── C8 and C9 with the acceptance time (CI-B-020 (6), CI-A-027 (3)) and the read-only exports (CI-A-027 (1)) ──

// acceptanceCase is a provisional claim whose deciding panel (dissenter: reviewer 2) closed at closed, paused by a
// review arbitration accepted at accepted (closed + 1 h); two independent items from before the panel closed.
type acceptanceCase struct {
	decided
	closed, accepted time.Time
}

func (h *harness) acceptanceCase() acceptanceCase {
	h.t.Helper()
	closed := h.clk.Now()
	d := h.decidedClaim("provisional", "supported", nil, [3]string{"supported", "supported", "refuted"}, 2)
	h.exec(`UPDATE review_panels SET closed_at = $2 WHERE id = $1`, d.panel, closed)
	ev := h.users(2)
	h.evidenceAt(d.claim, ev[0], "support", closed.Add(-2*time.Hour))
	h.evidenceAt(d.claim, ev[1], "support", closed.Add(-2*time.Hour))
	return acceptanceCase{decided: d, closed: closed, accepted: closed.Add(time.Hour)}
}

func (h *harness) inTx(f func(ctx context.Context, tx pgx.Tx) error) error {
	ctx := context.Background()
	return db.InTx(ctx, h.pool, func(tx pgx.Tx) error { return f(ctx, tx) })
}

// TestFR_RV_5_C8_EvidenceBeforeAcceptance_GoesToC5_Integration: an item created after the deciding panel closed and
// before the arbitration was accepted makes C8 hand the claim to C5 instead of a new 48 h: due_at := that item's
// creation time (the oldest such item), the verdict stays, no event; C4 then skips the claim (new evidence), the
// claim is a reopen candidate, and the reopen scan's C5 opens a new panel. An item created while the arbitration was
// open (after the acceptance) does not count by itself.
func TestFR_RV_5_C8_EvidenceBeforeAcceptance_GoesToC5_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	side := ArbitrationSide{svc: h.svc}
	c := h.acceptanceCase()
	late := h.users(3)
	first := c.closed.Add(20 * time.Minute)
	h.evidenceAt(c.claim, late[0], "refute", c.closed.Add(40*time.Minute))
	h.evidenceAt(c.claim, late[1], "refute", first)
	h.evidenceAt(c.claim, late[2], "refute", c.accepted.Add(time.Hour)) // during the arbitration
	h.clk.Set(c.accepted.Add(3 * time.Hour))

	require.NoError(t, h.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return side.ResumeObservation(ctx, tx, c.claim, c.accepted, h.clk.Now())
	}))
	st, verdict, due := h.state(c.claim)
	assert.Equal(t, "provisional", st)
	assert.Equal(t, "supported", *verdict, "C8: the verdict stays")
	require.NotNil(t, due)
	assert.True(t, first.Equal(*due), "due_at is the oldest item between the close and the acceptance: %s", due)
	assert.Empty(t, h.events(c.claim, "claim.status_changed"), "C8 writes no event")

	assert.Equal(t, FinalSkipNewEvidence, h.finalize(c.claim).Skip, "C4 never makes it final")
	cands, _, err := claim.ReopenCandidates(context.Background(), h.pool, h.clk.Now(), observation, 100000, claim.ObservationCursor{})
	require.NoError(t, err)
	assert.Contains(t, cands, c.claim, "the reopen scan finds it")
	res := h.reopen(c.claim)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.Equal(t, RuleC5, res.Rule)
	st, verdict, due = h.state(c.claim)
	assert.Equal(t, "in_review", st)
	assert.Nil(t, verdict)
	assert.Nil(t, due)
}

// TestFR_RV_5_C9_EvidenceBeforeAcceptance_GoesToC5_Integration: C9 flips the verdict to the dissenter's vote and
// writes claim.status_changed as always, but with an item from before the acceptance due_at is that item's time, not
// now + 48 h; with too few eligible reviewers C5 writes nothing and the claim waits (C4 still skips it); once
// reviewers exist the scan opens the panel.
func TestFR_RV_5_C9_EvidenceBeforeAcceptance_GoesToC5_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	c := h.acceptanceCase()
	item := c.accepted // at the acceptance itself: still counts (created_at <= accepted)
	h.evidenceAt(c.claim, h.users(1)[0], "refute", item)
	h.clk.Set(c.accepted.Add(2 * time.Hour))

	require.NoError(t, h.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return side.FlipVerdict(ctx, tx, c.panel, c.accepted, h.clk.Now())
	}))
	st, verdict, due := h.state(c.claim)
	assert.Equal(t, "provisional", st)
	assert.Equal(t, "refuted", *verdict, "C9: the dissenter's vote")
	require.NotNil(t, due)
	assert.True(t, item.Equal(*due))
	require.Len(t, h.events(c.claim, "claim.status_changed"), 1)

	own := []string{h.reviewer("health", 1), h.reviewer("health", 1), h.reviewer("health", 1)}
	threshold := h.aboveEveryone("health") // the shared database holds other tests' reviewers: none is eligible now
	svc := h.withParams(map[string]int64{KeyMinReputation: threshold})
	res, err := svc.Reopen(context.Background(), c.claim)
	require.NoError(t, err)
	assert.Equal(t, SkipFewCandidates, res.Skip, "no eligible reviewers yet: nothing written")
	st, _, _ = h.state(c.claim)
	assert.Equal(t, "provisional", st)
	fin, err := svc.Finalize(context.Background(), c.claim)
	require.NoError(t, err)
	assert.Equal(t, FinalSkipNewEvidence, fin.Skip, "C4 still skips it while it waits")

	h.raise("health", threshold, own...)
	res, err = svc.Reopen(context.Background(), c.claim)
	require.NoError(t, err)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.Equal(t, RuleC5, res.Rule)
	assert.ElementsMatch(t, own, res.ReviewerIDs)
}

// TestFR_RV_5_C8C9_NoEvidenceBeforeAcceptance_Restarts_Integration: the plain 48 h restart when no active item lies
// in (closed, accepted]: an item at the close itself, a folded item inside the window, an item after the acceptance,
// a zero acceptance time, and a deciding panel without closed_at (closed before migration 0014).
func TestFR_RV_5_C8C9_NoEvidenceBeforeAcceptance_Restarts_Integration(t *testing.T) {
	h := newHarness(t, 0)
	side := ArbitrationSide{svc: h.svc}
	for name, tc := range map[string]struct {
		setup    func(c acceptanceCase)
		accepted func(c acceptanceCase) time.Time
	}{
		"item at the close": {
			setup: func(c acceptanceCase) { h.evidenceAt(c.claim, h.users(1)[0], "refute", c.closed) },
		},
		"folded item": {
			setup: func(c acceptanceCase) {
				id := h.evidenceAt(c.claim, h.users(1)[0], "refute", c.closed.Add(time.Minute))
				h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, id)
			},
		},
		"item after the acceptance": {
			setup: func(c acceptanceCase) {
				h.evidenceAt(c.claim, h.users(1)[0], "refute", c.accepted.Add(time.Microsecond))
			},
		},
		"zero acceptance time": {
			setup:    func(c acceptanceCase) { h.evidenceAt(c.claim, h.users(1)[0], "refute", c.closed.Add(time.Minute)) },
			accepted: func(acceptanceCase) time.Time { return time.Time{} },
		},
		"panel without closed_at": {
			setup: func(c acceptanceCase) {
				h.exec(`UPDATE review_panels SET closed_at = NULL WHERE id = $1`, c.panel)
				h.evidenceAt(c.claim, h.users(1)[0], "refute", c.closed.Add(time.Minute))
			},
		},
	} {
		for _, flip := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				c := h.acceptanceCase()
				tc.setup(c)
				accepted := c.accepted
				if tc.accepted != nil {
					accepted = tc.accepted(c)
				}
				now := c.accepted.Add(2 * time.Hour).Truncate(time.Microsecond)
				h.clk.Set(now)
				require.NoError(t, h.inTx(func(ctx context.Context, tx pgx.Tx) error {
					if flip {
						return side.FlipVerdict(ctx, tx, c.panel, accepted, now)
					}
					return side.ResumeObservation(ctx, tx, c.claim, accepted, now)
				}))
				_, _, due := h.state(c.claim)
				require.NotNil(t, due)
				assert.True(t, now.Add(observation).Equal(*due), "flip=%v: a new observation, due %s", flip, due)
			})
		}
	}
}

// TestFR_RV_4_ArbitrationReads_LatestClosedPanelAndPanel_Integration (CI-A-027 (1)): the two read-only exports work on
// a read-only transaction and take no lock. LatestClosedPanel: the newest closed panel by round, "" without one,
// claim.ErrNotFound for an unknown claim. Panel: the claim, the dissenter's vote, the claim's verdict and creator, every
// reviewer of the panel ascending; ErrPanelNotFound for an unknown or open panel and for one without a dissenter.
func TestFR_RV_4_ArbitrationReads_LatestClosedPanelAndPanel_Integration(t *testing.T) {
	h := newHarness(t, 0)
	ctx := context.Background()
	due := h.clk.Now().Add(observation)
	d := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "supported"}, 2)
	plain := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "refuted"}, -1)
	none := h.decidedClaim("provisional", "refuted", &due, [3]string{"refuted", "refuted", "refuted"}, -1)
	h.exec(`DELETE FROM review_votes WHERE panel_id = $1`, none.panel)
	h.exec(`DELETE FROM review_panels WHERE id = $1`, none.panel)
	open := ids.NewULID()
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round) VALUES ($1, $2, 'open', 2)`, open, d.claim)
	var creator string
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT creator_id FROM claims WHERE id = $1`, d.claim).Scan(&creator))

	ro := func(f func(tx pgx.Tx)) {
		tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		f(tx)
	}
	ro(func(tx pgx.Tx) {
		id, err := LatestClosedPanel(ctx, tx, d.claim)
		require.NoError(t, err)
		assert.Equal(t, d.panel, id, "the open round-2 panel is not closed")
		id, err = LatestClosedPanel(ctx, tx, none.claim)
		require.NoError(t, err)
		assert.Empty(t, id)
		_, err = LatestClosedPanel(ctx, tx, ids.NewULID())
		assert.ErrorIs(t, err, claim.ErrNotFound)

		f, err := Panel(ctx, tx, d.panel)
		require.NoError(t, err)
		assert.Equal(t, PanelFacts{
			ClaimID: d.claim, Decision: "supported", Verdict: "refuted", ClaimCreatorID: creator,
			PanelReviewerIDs: d.reviewers,
		}, f)
		for name, p := range map[string]string{"unknown": ids.NewULID(), "open": open, "no dissenter": plain.panel} {
			_, err := Panel(ctx, tx, p)
			assert.ErrorIs(t, err, ErrPanelNotFound, name)
		}
	})

	// No lock: a concurrent transaction that holds the panel FOR UPDATE does not block the reads.
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT 1 FROM review_panels WHERE id = $1 FOR UPDATE`, d.panel)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT 1 FROM claims WHERE id = $1 FOR UPDATE`, d.claim)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		rtx, err := h.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = rtx.Rollback(ctx) }()
		if _, err := LatestClosedPanel(ctx, rtx, d.claim); err != nil {
			done <- err
			return
		}
		_, err = Panel(ctx, rtx, d.panel)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the read-only exports waited for a row lock")
	}
}

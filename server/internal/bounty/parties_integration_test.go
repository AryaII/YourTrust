//go:build integration

package bounty

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// CI-B-028 (3), for the notifications of module claim (FR-AC-5): PartiesOf names the poster, the taker and the claim
// of a bounty in any state, and bounty.status_changed carries the taker at the time of the event.

func (h *harness) claimOf(id string) string {
	h.t.Helper()
	var c string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT claim_id FROM bounties WHERE id=$1`, id).Scan(&c))
	return c
}

// PartiesOf on the pool and on a transaction: open (no taker), in progress (the taker), an ended bounty, an unknown
// and a malformed id (ErrBountyNotFound).
func TestFR_AC_5_BountyPartiesOf_Integration(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	poster := h.user()
	h.fund(poster, 1000)
	open := h.published(poster, 100)
	got, err := PartiesOf(ctx, h.pool, open)
	require.NoError(t, err)
	assert.Equal(t, Parties{BountyID: open, PosterID: poster, ClaimID: h.claimOf(open)}, got)

	p2, taker, running := h.inProgress(100)
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		got, err = PartiesOf(ctx, tx, running)
		return err
	}))
	assert.Equal(t, Parties{BountyID: running, PosterID: p2, TakerID: taker, ClaimID: h.claimOf(running)}, got)

	p3, t3, done := h.awaitingAcceptance(100)
	w := h.accept(p3, newKey(), done)
	require.Equal(t, 200, w.Code, w.Body.String())
	got, err = PartiesOf(ctx, h.pool, done)
	require.NoError(t, err)
	assert.Equal(t, t3, got.TakerID, "a completed bounty keeps its taker")

	for _, id := range []string{ids.NewULID(), "x"} {
		_, err := PartiesOf(ctx, h.pool, id)
		assert.True(t, errors.Is(err, ErrBountyNotFound), "%s: %v", id, err)
	}
}

// taker_id on the AI rules: B2 names the AI user, B7 and B8b keep it, B3b from open has none.
func TestFR_AC_5_StatusChangedTakerIDOnAIRules_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	takerOf := func(id, reason string) []string {
		t.Helper()
		var out []string
		rows, err := h.pool.Query(context.Background(), `SELECT COALESCE(payload->'payload'->>'taker_id', '-')
			FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'reason'=$3
			ORDER BY created_at, id`, id, EventStatusChanged, reason)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}

	id := h.publishedAIAPI(poster, 100)
	for round := 1; round <= 3; round++ {
		v, err := h.applyVerify(h.verifyOK(id, ai))
		require.NoError(t, err)
		_, err = h.applyResult(precheckResult(id, v.SubmissionID, round, false))
		require.NoError(t, err)
	}
	assert.Equal(t, []string{ai}, takerOf(id, "taken"))
	assert.Equal(t, []string{ai, ai, ai}, takerOf(id, "submitted"))
	assert.Equal(t, []string{ai, ai}, takerOf(id, "precheck_failed"))
	assert.Equal(t, []string{ai}, takerOf(id, "ai_failed"), "B8b")

	open := h.publishedAIAPI(poster, 100)
	got, err := h.failVerify(h.dispatch(open))
	require.NoError(t, err)
	require.Equal(t, "B3b", got.Rule)
	assert.Equal(t, []string{"-"}, takerOf(open, "ai_failed"), "B3b from open: no taker, no taker_id")
}

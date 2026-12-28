//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// TestFR_AC_5_ReviewArbitrationWiring_Integration (CI-B-028 (2)): on the production wiring (notifier-claims over
// adapters.NotificationFacts: review.Dissenters + arbitration.PanelArbitrations + claim.Directory.Heads), the real
// review.arbitration_status_changed envelope that R3 wrote tells the three arbitrators 「你被指派为仲裁员」 and the
// dissenter 「你的案件请你陈述」, with the claim's title and a link to the case. Another closed panel of the same claim
// with another dissenter (no case of its own) is not told; neither are the claim's creator or the other reviewers.
// The same envelope again writes nothing.
func TestFR_AC_5_ReviewArbitrationWiring_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	c, arbs, _ := h.reviewAwaiting("refuted")

	other := h.user() // the dissenter of an older round without an arbitration
	h.exec(`INSERT INTO review_panels (id, claim_id, status, round, dissent_reviewer_id, dissent_decision, dissent_until)
		VALUES ($1, $2, 'closed', 0, $3, 'supported', now())`, ids.NewULID(), c.claim, other)

	var env []byte
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT payload FROM outbox_events WHERE aggregate_id = $1
		AND event_type = 'review.arbitration_status_changed' AND payload->'payload'->>'to_status' = 'awaiting_statements'`,
		c.claim).Scan(&env))
	hd := &notification.Handler{Group: notification.GroupClaims, DB: h.pool, Facts: adapters.NotificationFacts{}, Clock: h.clk}
	require.NoError(t, hd.Handle(ctx, kafka.Record{Value: env}))
	require.NoError(t, hd.Handle(ctx, kafka.Record{Value: env}), "redelivery")

	var title string
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT title FROM claims WHERE id = $1`, c.claim).Scan(&title))
	type note struct{ Type, Title, Body, LinkKind, LinkID string }
	rowsOf := func(user string) []note {
		rs, err := h.pool.Query(ctx, `SELECT type, payload->>'title', payload->>'body', payload->'link'->>'kind',
			payload->'link'->>'id' FROM notifications WHERE user_id = $1`, user)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rs, func(r pgx.CollectableRow) (note, error) {
			var n note
			return n, r.Scan(&n.Type, &n.Title, &n.Body, &n.LinkKind, &n.LinkID)
		})
		require.NoError(t, err)
		return out
	}
	for _, a := range arbs {
		rs := rowsOf(a)
		require.Len(t, rs, 1, "once per arbitrator however often the event arrives")
		assert.Equal(t, notification.TypeArbitrationAssigned, rs[0].Type)
		assert.Equal(t, "你被指派为仲裁员", rs[0].Title)
		assert.Contains(t, rs[0].Body, "「"+title+"」")
		assert.Equal(t, "arbitration", rs[0].LinkKind)
		assert.Equal(t, c.arb, rs[0].LinkID)
	}
	rs := rowsOf(c.dissenter)
	require.Len(t, rs, 1)
	assert.Equal(t, notification.TypeArbitrationStatement, rs[0].Type)
	assert.Equal(t, "你的案件请你陈述", rs[0].Title)
	assert.Equal(t, c.arb, rs[0].LinkID)
	for _, u := range append([]string{other, c.creator}, c.reviewers[0], c.reviewers[2]) {
		assert.Empty(t, rowsOf(u), "not a party of this case")
	}

	// the adapter alone: an unknown case on the claim, and a claim without dissent panels
	got, err := adapters.NotificationFacts{}.ReviewDissenter(ctx, mustTx(t, h), c.claim, ids.NewULID())
	require.NoError(t, err)
	assert.Empty(t, got)
	got, err = adapters.NotificationFacts{}.ReviewDissenter(ctx, mustTx(t, h), ids.NewULID(), c.arb)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// mustTx opens a read-only transaction rolled back when the test ends.
func mustTx(t *testing.T, h *arbHarness) pgx.Tx {
	t.Helper()
	tx, err := h.pool.BeginTx(context.Background(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

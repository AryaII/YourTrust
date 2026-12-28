//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_AC_7_PendingArbitrationsWiring_Integration: the production adapter of UserMe.pending_arbitrations
// (accountPending over arbitration.PendingCount, with the API clock) gives 0 to both parties of an accepted case and
// 1 to each once A2 has drawn the arbitrators and both owe a statement.
func TestFR_AC_7_PendingArbitrationsWiring_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	c := h.accepted(10)
	adapter := accountPending{pool: h.pool, clk: h.clk}
	for _, u := range []string{c.poster, c.taker} {
		n, err := adapter.PendingArbitrations(ctx, u)
		require.NoError(t, err)
		require.Zero(t, n, "accepted: nothing to do yet")
	}
	res, err := h.assigner(c.claim, h.arbitrators(3)...).Assign(ctx, h.pool, c.arb)
	require.NoError(t, err)
	require.Len(t, res.ArbitratorIDs, 3, res.Skip)
	for _, u := range []string{c.poster, c.taker} {
		n, err := adapter.PendingArbitrations(ctx, u)
		require.NoError(t, err)
		require.Equal(t, 1, n, "awaiting_statements: a statement is owed")
	}
}

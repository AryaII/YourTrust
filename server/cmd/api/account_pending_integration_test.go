//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
)

// TestFR_AC_7_PendingArbitrationsWiring_Integration: the production adapter of UserMe.pending_as_arbitrator and
// pending_as_party (accountPending over arbitration.PendingCounts, with the API clock; CI-C-017 (5)) gives nothing to
// both parties of an accepted case, one statement owed as a party to each once A2 has drawn the arbitrators, and
// nothing to the arbitrators before deciding; it agrees with module arbitration's split for every user.
func TestFR_AC_7_PendingArbitrationsWiring_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	c := h.accepted(10)
	adapter := accountPending{pool: h.pool, clk: h.clk}
	for _, u := range []string{c.poster, c.taker} {
		p, err := adapter.PendingArbitrations(ctx, u)
		require.NoError(t, err)
		require.Equal(t, account.Pending{}, p, "accepted: nothing to do yet")
	}
	res, err := h.assigner(c.claim, h.arbitrators(3)...).Assign(ctx, h.pool, c.arb)
	require.NoError(t, err)
	require.Len(t, res.ArbitratorIDs, 3, res.Skip)
	for _, u := range []string{c.poster, c.taker} {
		p, err := adapter.PendingArbitrations(ctx, u)
		require.NoError(t, err)
		require.Equal(t, account.Pending{AsParty: 1}, p, "awaiting_statements: a statement is owed as a party")
	}
	for _, a := range res.ArbitratorIDs {
		p, err := adapter.PendingArbitrations(ctx, a)
		require.NoError(t, err)
		require.Equal(t, account.Pending{}, p, "an arbitrator has nothing to vote on before deciding")
	}

	// A second case of the same three arbitrators in deciding: each has one vote owed as an arbitrator, while the
	// first case still counts for its parties only.
	arbs := res.ArbitratorIDs
	d := h.accepted(10)
	h.deciding(d, arbs)
	for _, a := range arbs {
		p, err := adapter.PendingArbitrations(ctx, a)
		require.NoError(t, err)
		require.Equal(t, account.Pending{AsArbitrator: 1}, p, "deciding: a vote is owed as an arbitrator")
	}
	for _, u := range append([]string{c.poster, c.taker, d.poster, d.taker}, arbs...) {
		p, err := adapter.PendingArbitrations(ctx, u)
		require.NoError(t, err)
		want := h.pendingCounts(u)
		require.Equal(t, account.Pending{AsArbitrator: int(want.AsArbitrator), AsParty: int(want.AsParty)}, p,
			"the adapter agrees with module arbitration's split")
	}
}

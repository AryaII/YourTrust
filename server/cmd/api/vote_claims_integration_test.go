//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// TestFR_CL_4_VoteClaimsAdapter_Integration: the production vote.Claims (claim.Directory through voteClaims) maps an
// unknown claim to vote.ErrClaimNotFound and reports the folded state (E34) on the caller's transaction.
func TestFR_CL_4_VoteClaimsAdapter_Integration(t *testing.T) {
	pool := testenv.PG(t)
	u := testenv.NewUser(t, pool, "human")
	normal, folded := testenv.NewClaim(t, pool, u, false), testenv.NewClaim(t, pool, u, true)
	require.NoError(t, db.InTx(context.Background(), pool, func(tx pgx.Tx) error {
		ctx := context.Background()
		c, err := voteClaims{}.Claim(ctx, tx, normal.ID)
		require.NoError(t, err)
		require.False(t, c.Folded)
		c, err = voteClaims{}.Claim(ctx, tx, folded.ID)
		require.NoError(t, err)
		require.True(t, c.Folded)
		_, err = voteClaims{}.Claim(ctx, tx, ids.NewULID())
		require.ErrorIs(t, err, vote.ErrClaimNotFound)
		return nil
	}))
}

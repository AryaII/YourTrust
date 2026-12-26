//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_1_WorkerVoteAdapter_Integration: the job as the worker wires it (hotVotes over vote.Reader) counts the
// vote rows of both kinds into claims.vote_count and new likes into hot_score. Scoped to the test's claim: a full
// run would reset hot_score values that other packages' tests set by hand in the shared database.
func TestFR_CL_1_WorkerVoteAdapter_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	creator := testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, creator, false)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `UPDATE claims SET hot_score = 0 WHERE id = $1`, c.ID); err != nil {
			t.Errorf("reset hot_score: %v", err)
		}
	})
	now := clk.Now()
	for i, kind := range []string{"like", "like", "credibility"} {
		value, at := "like", now
		if kind == "credibility" {
			value, at = "credible", now.Add(-48*time.Hour) // old: counted in vote_count, not as new
		}
		u := testenv.NewUser(t, pool, "human")
		_, err := pool.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value, created_at, updated_at)
		                          VALUES ($1, $2, $3, $4, $5, $6, $6)`, ids.NewULID(), c.ID, u, kind, value, at)
		require.NoError(t, err, i)
	}

	j := &claim.HotJob{Pool: pool, Clock: clk, Votes: hotVotes{}, Params: params.New(pool, clk), Log: quietLog}
	run, err := j.Recompute(ctx, []string{c.ID})
	require.NoError(t, err)
	require.Equal(t, 1, run.Updated)
	require.False(t, run.Redis, "no Redis client: PostgreSQL only")

	var score float64
	var votes int
	require.NoError(t, pool.QueryRow(ctx, `SELECT hot_score, vote_count FROM claims WHERE id = $1`, c.ID).Scan(&score, &votes))
	require.Equal(t, 3, votes, "both kinds")
	require.InDelta(t, 2.0, score, 1e-9, "2 new likes × 1")
}

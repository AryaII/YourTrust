//go:build integration

package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_RV_6_SeedReviewers_EligibleAndRepeatable_Integration: every seeded user can review and arbitrate in the
// domain (switches on, reputation ≥ 80 as the sum of its events, ≥ 5 votes), can log in with the printed password,
// and a second run tops up nothing and changes only the passwords.
func TestFR_RV_6_SeedReviewers_EligibleAndRepeatable_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	h := account.NewHasher(account.TestHashParams, 2)
	const domain = "rule_of_law"

	first, err := seedReviewers(ctx, pool, h, domain, time.Now())
	require.NoError(t, err)
	require.Len(t, first, SeedReviewerCount)
	second, err := seedReviewers(ctx, pool, h, domain, time.Now())
	require.NoError(t, err)

	for i, l := range second {
		assert.Equal(t, first[i].UserID, l.UserID, "same user on the second run")
		assert.NotEqual(t, first[i].Password, l.Password, "a new password on every run")
		var reviewer, arbitrator bool
		var status, hash string
		require.NoError(t, pool.QueryRow(ctx, `SELECT is_reviewer, is_arbitrator, status, password_hash FROM users WHERE id = $1`, l.UserID).
			Scan(&reviewer, &arbitrator, &status, &hash))
		assert.True(t, reviewer && arbitrator)
		assert.Equal(t, "normal", status)
		ok, err := h.Verify(ctx, l.Password, hash)
		require.NoError(t, err)
		assert.True(t, ok, "the printed password logs in")

		var score, sum, events, votes int64
		require.NoError(t, pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = $2::text`, l.UserID, domain).Scan(&score))
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*), COALESCE(sum(delta), 0) FROM reputation_events WHERE user_id = $1 AND domain = $2::text`,
			l.UserID, domain).Scan(&events, &sum))
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM review_votes WHERE reviewer_id = $1 AND status = 'voted'`, l.UserID).Scan(&votes))
		assert.GreaterOrEqual(t, score, int64(80))
		assert.Equal(t, score, sum, "score = Σ reputation_events")
		assert.GreaterOrEqual(t, votes, int64(5))
		assert.Equal(t, []int64{score, votes}, []int64{l.Score, l.Reviews}, "what is printed is what is stored")
		if first[i].Score < seedReputation {
			assert.Equal(t, int64(1), events, "the second run added no event")
		}
	}

	var buf bytes.Buffer
	printSeedLogins(&buf, domain, second)
	assert.Contains(t, buf.String(), second[0].Email)
	assert.Contains(t, buf.String(), second[0].Password)
}

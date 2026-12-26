//go:build integration

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_RV_6_SeedReviewers_EligibleAndRepeatable_Integration: every seeded user can review and arbitrate in the
// domain (switches on, reputation ≥ 80 as the sum of its events, ≥ 5 votes), can log in with the printed password,
// and a second run adds no reputation event and no vote and changes only the passwords.
//
// The users get a random tag, and their switches are turned off when the test ends, so the shared database is not
// left with eligible reviewers that a later selection test could pick.
func TestFR_RV_6_SeedReviewers_EligibleAndRepeatable_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	h := account.NewHasher(account.TestHashParams, 2)
	const domain = "other"
	id := ids.NewULID()
	tag := "T" + strings.ToLower(id[len(id)-4:])

	first, err := seedReviewers(ctx, pool, h, false, domain, tag, time.Now())
	require.NoError(t, err)
	require.Len(t, first, SeedReviewerCount)
	userIDs := make([]string, len(first))
	for i, l := range first {
		userIDs[i] = l.UserID
	}
	t.Cleanup(func() { // both switches in one statement: ck_users_arbitrator_is_reviewer allows it; a failure fails the test
		tag, err := pool.Exec(context.Background(), `UPDATE users SET is_arbitrator = false, is_reviewer = false WHERE id = ANY($1::bpchar[])`, userIDs)
		if err != nil || tag.RowsAffected() != int64(len(userIDs)) {
			t.Errorf("switch the seeded reviewers off: %v (rows %d of %d)", err, tag.RowsAffected(), len(userIDs))
		}
	})
	counts := func() (events, votes int64) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM reputation_events WHERE user_id = ANY($1::bpchar[])`, userIDs).Scan(&events))
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM review_votes WHERE reviewer_id = ANY($1::bpchar[])`, userIDs).Scan(&votes))
		return events, votes
	}
	events1, votes1 := counts()
	assert.Equal(t, []int64{SeedReviewerCount, SeedReviewerCount * seedReviews}, []int64{events1, votes1}, "first run: one event and 5 votes each")

	second, err := seedReviewers(ctx, pool, h, false, domain, tag, time.Now())
	require.NoError(t, err)
	events2, votes2 := counts()
	assert.Equal(t, []int64{events1, votes1}, []int64{events2, votes2}, "the second run adds no event and no vote")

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

		var score, sum int64
		require.NoError(t, pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = $2::text`, l.UserID, domain).Scan(&score))
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(sum(delta), 0) FROM reputation_events WHERE user_id = $1 AND domain = $2::text`,
			l.UserID, domain).Scan(&sum))
		assert.GreaterOrEqual(t, score, int64(80))
		assert.Equal(t, score, sum, "score = Σ reputation_events")
		assert.Equal(t, []int64{score, seedReviews}, []int64{l.Score, l.Reviews}, "what is printed is what is stored")
	}

	var buf bytes.Buffer
	printSeedLogins(&buf, domain, second)
	assert.Contains(t, buf.String(), second[0].Email)
	assert.Contains(t, buf.String(), second[0].Password)
}

// TestFR_RV_6_SeedReviewers_ProductionRefusedInTheTransaction_Integration: even when called past the command's own
// check, ApplyDevSeedReputation refuses production and the whole seed rolls back.
func TestFR_RV_6_SeedReviewers_ProductionRefusedInTheTransaction_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	id := ids.NewULID()
	tag := "P" + strings.ToLower(id[len(id)-4:])
	_, err := seedReviewers(ctx, pool, account.NewHasher(account.TestHashParams, 2), true, "other", tag, time.Now())
	require.ErrorIs(t, err, account.ErrDevSeedInProduction)
	var n int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email LIKE $1`, "seed"+strings.ToLower(tag)+".%").Scan(&n))
	assert.Zero(t, n, "nothing committed")
}

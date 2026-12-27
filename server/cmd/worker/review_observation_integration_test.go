//go:build integration

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// TestFR_RV_4_SettlementProductionWiring_Integration: C4 on the worker's service writes the outbox envelope, and the
// production reputation-settler reads that very envelope: the supporting author +3, the agreeing reviewers +2, the
// other −1 (applied 0). Delivering it again changes nothing.
func TestFR_RV_4_SettlementProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	creator := testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, creator, false).ID
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	exec(`UPDATE claims SET verdict_state = 'provisional', verdict = 'supported', due_at = $2 WHERE id = $1`, c, due)
	author := testenv.NewUser(t, pool, "human")
	exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at) VALUES ($1, $2, $3,
		'support', '测试证据', 'https://example.org/a', $4)`, ids.NewULID(), c, author, due.Add(-49*time.Hour))
	panel := ids.NewULID()
	exec(`INSERT INTO review_panels (id, claim_id, status, round) VALUES ($1, $2, 'closed', 1)`, panel, c)
	decisions := []string{"supported", "supported", "refuted"}
	reviewers := make([]string, 3)
	for i, d := range decisions {
		reviewers[i] = testenv.NewUser(t, pool, "human")
		exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
			VALUES ($1, $2, $3, 'voted', $4, '固定数据的署名理由，十个字以上', now())`, ids.NewULID(), panel, reviewers[i], d)
	}

	svc := review.NewService(review.Deps{Pool: pool, Clock: clock.Real{}, Log: quietLog})
	res, err := svc.Finalize(ctx, c)
	require.NoError(t, err)
	require.True(t, res.Finalized, res.Skip)

	var env json.RawMessage
	require.NoError(t, pool.QueryRow(ctx, `SELECT payload FROM outbox_events WHERE aggregate_id = $1
		AND event_type = 'reputation.settlement_requested'`, c).Scan(&env))
	h := newReputationSettler(Deps{Pool: pool, Log: quietLog}, clock.Real{})
	rec := kafka.Record{Topic: topicClaimEvents, Value: env}
	require.NoError(t, h.Handle(ctx, rec))
	require.NoError(t, h.Handle(ctx, rec)) // redelivered

	score := func(u string) (s int) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE((SELECT score FROM user_domain_reputation
			WHERE user_id = $1 AND domain = 'health'), -1)`, u).Scan(&s))
		return s
	}
	assert.Equal(t, 3, score(author))
	assert.Equal(t, []int{2, 2, 0}, []int{score(reviewers[0]), score(reviewers[1]), score(reviewers[2])})
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM reputation_events WHERE user_id = ANY($1::bpchar[])`,
		append([]string{author}, reviewers...)).Scan(&n))
	assert.Equal(t, 4, n, "one event per rule and user")
}

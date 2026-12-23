//go:build integration

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// claimVotes adapts vote.Reader to claim.Votes, as cmd/api does.
type claimVotes struct{}

func (claimVotes) Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error) {
	return vote.Reader{}.Stats(ctx, tx, claimID)
}

func (claimVotes) Mine(ctx context.Context, q claimdb.DBTX, claimID, userID string) (oapi.MyVotes, error) {
	return vote.Reader{}.Mine(ctx, q, claimID, userID)
}

// TestFR_PL_3_ResultHandlerDeliveredTwice_Integration: the ai-result-handler job on the namespace's PostgreSQL and
// Redis. A summary request goes out through the outbox; its ai.summary_completed, delivered twice, is stored once and
// served; an ai.task_failed for the same task afterwards changes nothing (one terminal result per task_id).
func TestFR_PL_3_ResultHandlerDeliveredTwice_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx := context.Background()
	creator, voter := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, creator, false)
	_, err := pool.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'credibility', 'credible')`,
		ids.NewULID(), c.ID, voter)
	require.NoError(t, err)

	svc := claim.NewService(claim.Deps{Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}, Log: quietLog, Votes: claimVotes{},
		Users: account.Directory{}})
	viewer := claim.Viewer{LoggedIn: true, UserID: voter, Kind: "human"}
	_, err = svc.AiSummary(ctx, viewer, c.ID)
	require.ErrorContains(t, err, "AI_UNAVAILABLE", "no summary yet: 503")

	var task map[string]any
	var env []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT payload FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`,
		c.ID, claim.EventSummaryRequested).Scan(&env))
	var req struct{ Payload map[string]any }
	require.NoError(t, json.Unmarshal(env, &req))
	task = req.Payload

	h := &aiResults{Log: quietLog, Summaries: &claim.SummaryResults{Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}}}
	done := `{"event_id":"` + "5f0e8a52-4b51-4d8e-9a33-6f0f6f1c2a01" + `","event_type":"ai.summary_completed","event_version":1,` +
		`"occurred_at":"2026-12-23T10:00:00Z","aggregate_type":"claim","aggregate_id":"` + c.ID + `","request_id":null,` +
		`"producer":"ai-service","payload":{"task_id":"` + task["task_id"].(string) + `","claim_id":"` + c.ID +
		`","evidence_hash":"` + task["evidence_hash"].(string) + `","summary":"目前还没有证据，暂无可整理的内容。","model":"",` +
		`"tokens_in":0,"tokens_out":0}}`
	for range 2 {
		require.NoError(t, h.Handle(ctx, kafka.Record{Value: []byte(done)}))
	}
	failed := `{"event_id":"5f0e8a52-4b51-4d8e-9a33-6f0f6f1c2a02","event_type":"ai.task_failed","event_version":1,` +
		`"aggregate_type":"ai_task","aggregate_id":"` + task["task_id"].(string) + `","payload":{"task_id":"` +
		task["task_id"].(string) + `","task":"summary","error_code":"INTERNAL","retryable":false}}`
	require.NoError(t, h.Handle(ctx, kafka.Record{Value: []byte(failed)}))

	s, err := svc.AiSummary(ctx, viewer, c.ID)
	require.NoError(t, err)
	require.Equal(t, "目前还没有证据，暂无可整理的内容。", s.Summary)
	require.Equal(t, 0, s.EvidenceCount)
	require.WithinDuration(t, time.Now(), s.GeneratedAt, time.Minute)

	var rows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`,
		c.ID, claim.EventSummaryRequested).Scan(&rows))
	require.Equal(t, 1, rows)
	raw, err := rdb.Get(ctx, claim.SummaryTaskKey(n, c.ID)).Result()
	require.NoError(t, err)
	require.True(t, strings.Contains(raw, `"state":"done"`), raw)
}

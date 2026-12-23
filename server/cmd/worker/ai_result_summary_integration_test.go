//go:build integration

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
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

// TestFR_PL_3_ResultHandlerHandledTwice_Integration: the shared ai-result-handler job (pre-check and summary parts) on
// the namespace's PostgreSQL, no Redis (Handle is called directly, no Kafka). A summary request goes out through the
// outbox; its ai.summary_completed, handled twice, is stored once, with one processed_events row in the same
// transaction (CI-B-013 (1)), and served; an ai.task_failed for the same task afterwards is recorded as processed and
// changes nothing (one terminal result per task_id).
func TestFR_PL_3_ResultHandlerHandledTwice_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	creator, voter := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, creator, false)
	_, err := pool.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'credibility', 'credible')`,
		ids.NewULID(), c.ID, voter)
	require.NoError(t, err)

	svc := claim.NewService(claim.Deps{Pool: pool, Clock: clock.Real{}, Log: quietLog, Votes: claimVotes{},
		Users: account.Directory{}})
	viewer := claim.Viewer{LoggedIn: true, UserID: voter, Kind: "human"}
	_, err = svc.AiSummary(ctx, viewer, c.ID)
	require.ErrorContains(t, err, "AI_UNAVAILABLE", "no summary yet: 503")

	var env []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT payload FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`,
		c.ID, claim.EventSummaryRequested).Scan(&env))
	var req struct{ Payload map[string]any }
	require.NoError(t, json.Unmarshal(env, &req))
	task := req.Payload

	h := newResultHandler(pool) // the shared job as runAIResultHandler builds it: pre-check part and summary part
	h.Summaries = &aiSummaryHandler{Log: quietLog, Summaries: &claim.SummaryResults{Clock: clock.Real{}},
		Tx: processedTx{Pool: pool}}
	evID := uuid.New()
	done := `{"event_id":"` + evID.String() + `","event_type":"ai.summary_completed","event_version":1,` +
		`"occurred_at":"2026-12-23T10:00:00Z","aggregate_type":"claim","aggregate_id":"` + c.ID + `","request_id":null,` +
		`"producer":"ai-service","payload":{"task_id":"` + task["task_id"].(string) + `","claim_id":"` + c.ID +
		`","evidence_hash":"` + task["evidence_hash"].(string) + `","summary":"目前还没有证据，暂无可整理的内容。","model":"",` +
		`"tokens_in":7,"tokens_out":9}}`
	for range 2 {
		require.NoError(t, h.Handle(ctx, kafka.Record{Value: []byte(done)}))
	}
	failID := uuid.New()
	failed := `{"event_id":"` + failID.String() + `","event_type":"ai.task_failed","event_version":1,` +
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
	var marks int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM processed_events WHERE consumer_group = $1
		AND event_id = ANY($2)`, groupAIResultHandler, []uuid.UUID{evID, failID}).Scan(&marks))
	require.Equal(t, 2, marks, "both event_ids are recorded once")
	var status string
	var tin, tout int
	require.NoError(t, pool.QueryRow(ctx, `SELECT status, tokens_in, tokens_out FROM ai_summary_tasks WHERE task_id = $1`,
		task["task_id"]).Scan(&status, &tin, &tout))
	require.Equal(t, []any{"done", 7, 9}, []any{status, tin, tout}, "the failure after the result changed nothing")
}

// TestFR_PL_3_ResultHandlerRollsBack_Integration: when applying fails, neither the processed_events row nor the effect
// is written, so the redelivery applies the event (AGENTS.md §8: the mark and the effect commit together).
func TestFR_PL_3_ResultHandlerRollsBack_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	evID := uuid.New()
	boom := context.DeadlineExceeded
	dup, err := processedTx{Pool: pool}.Once(ctx, evID, func(pgx.Tx) error { return boom })
	require.ErrorIs(t, err, boom)
	require.False(t, dup)
	called := false
	dup, err = processedTx{Pool: pool}.Once(ctx, evID, func(pgx.Tx) error { called = true; return nil })
	require.NoError(t, err)
	require.False(t, dup)
	require.True(t, called, "the retry is applied")
	dup, err = processedTx{Pool: pool}.Once(ctx, evID, func(pgx.Tx) error { t.Fatal("applied twice"); return nil })
	require.NoError(t, err)
	require.True(t, dup)
}

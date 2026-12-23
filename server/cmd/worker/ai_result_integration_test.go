//go:build integration

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// awaitingPrecheck writes a mode=human bounty in ai_precheck with its first submission, as B1, B2 and B5 leave it,
// money included: the poster is topped up and P-PUBLISH freezes reward + hold in the same transaction. The row
// outlives the test in the shared database, and later tests' scans (auto-accept) and the NFR-CONS reconciliation
// read every bounty, so it must be a consistent one.
func awaitingPrecheck(t *testing.T, pool *pgxpool.Pool) (bountyID, subID string) {
	t.Helper()
	const reward, fee, hold = 100, 1, 20
	ctx := context.Background()
	poster, taker := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, poster, false).ID
	bountyID, subID = ids.NewULID(), ids.NewULID()
	p := ledger.NewPoster(clock.Real{}, outbox.ProducerServer)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee,
			compensation_hold, hold_state, acceptance_criteria, status, deadline, submission_count)
			VALUES ($1, $2, $3, $4, 'human', $5, $6, $7, 'held', '请提供原始报道的链接和发布时间', 'ai_precheck', now() + interval '2 days', 1)`,
			bountyID, claimID, poster, taker, reward, fee, hold); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bounty_submissions (id, bounty_id, taker_id, seq, evidence_refs)
			VALUES ($1, $2, $3, 1, '[{"stance":"support","body":"官方公告","source_url":"https://example.com/a"}]')`,
			subID, bountyID, taker); err != nil {
			return err
		}
		if _, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), poster, reward+fee+hold)); err != nil {
			return err
		}
		_, err := p.Post(ctx, tx, ledger.PublishPosting(bountyID, poster, reward, fee, hold))
		return err
	}))
	return bountyID, subID
}

func resultRecord(t *testing.T, eventID uuid.UUID, eventType string, payload any) kafka.Record {
	t.Helper()
	b, err := json.Marshal(map[string]any{"event_id": eventID, "event_type": eventType, "event_version": 1,
		"payload": payload, "request_id": "req-ai-result"})
	require.NoError(t, err)
	return kafka.Record{Topic: "ai.results", Value: b}
}

func bountyState(t *testing.T, pool *pgxpool.Pool, id string) (status string, version int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT status, version FROM bounties WHERE id=$1`, id).Scan(&status, &version))
	return status, version
}

func processed(t *testing.T, pool *pgxpool.Pool, eventID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM processed_events WHERE consumer_group=$1 AND event_id=$2`,
		groupAIResultHandler, eventID).Scan(&n))
	return n
}

func newResultHandler(pool *pgxpool.Pool) *aiResultHandler {
	clk := clock.Real{}
	return &aiResultHandler{Pool: pool, Svc: bounty.NewService(bounty.Deps{Pool: pool, Clock: clk}), Clock: clk, Log: quietLog}
}

// TestFR_BT_5_ResultHandler_Integration: ai.precheck_completed through the handler applies B9 once, in the same
// transaction as its processed_events row; the same event again writes nothing; a contradicting result with another
// event_id is recorded as processed and ignored; results of other tasks are not touched.
func TestFR_BT_5_ResultHandler_Integration(t *testing.T) {
	pool := testenv.PG(t)
	h := newResultHandler(pool)
	ctx := context.Background()
	id, sub := awaitingPrecheck(t, pool)
	payload := func(result string) map[string]any {
		return map[string]any{"task_id": ids.NewULID(), "bounty_id": id, "submission_id": sub, "round": 1, "result": result,
			"reasons": []string{}, "model": "fake", "tokens_in": 1, "tokens_out": 1, "latency_ms": 1}
	}

	ev := uuid.New()
	rec := resultRecord(t, ev, eventPrecheckComplete, payload("pass"))
	require.NoError(t, h.Handle(ctx, rec))
	status, version := bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", status)
	assert.Equal(t, 1, processed(t, pool, ev))

	require.NoError(t, h.Handle(ctx, rec), "redelivery")
	_, v2 := bountyState(t, pool, id)
	assert.Equal(t, version, v2)

	other := uuid.New()
	require.NoError(t, h.Handle(ctx, resultRecord(t, other, eventPrecheckComplete, payload("fail"))))
	s3, v3 := bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", s3)
	assert.Equal(t, version, v3)
	assert.Equal(t, 1, processed(t, pool, other))

	summary := uuid.New()
	require.NoError(t, h.Handle(ctx, resultRecord(t, summary, "ai.summary_completed", map[string]any{})))
	assert.Equal(t, 0, processed(t, pool, summary), "left for the summary handler")

	// a result for a submission that does not exist can never apply: permanent, nothing kept
	bad := uuid.New()
	p := payload("pass")
	p["submission_id"] = ids.NewULID()
	err := h.Handle(ctx, resultRecord(t, bad, eventPrecheckComplete, p))
	require.True(t, kafka.IsPermanent(err), "%v", err)
	assert.Equal(t, 0, processed(t, pool, bad))
}

// TestFR_BT_5_E54_ResultHandlerTaskFailed_Integration: a pre-check ai.task_failed for the task recorded at dispatch
// skips the pre-check (B9b); one for a task nobody recorded is permanent and leaves no trace.
func TestFR_BT_5_E54_ResultHandlerTaskFailed_Integration(t *testing.T) {
	pool := testenv.PG(t)
	h := newResultHandler(pool)
	ctx := context.Background()
	id, sub := awaitingPrecheck(t, pool)
	task := ids.NewULID()
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		ok, err := bounty.RecordPrecheckTask(ctx, tx, sub, task, time.Now())
		require.True(t, ok)
		return err
	}))

	ev := uuid.New()
	require.NoError(t, h.Handle(ctx, resultRecord(t, ev, eventTaskFailed,
		map[string]any{"task_id": task, "task": "precheck", "error_code": "MODEL_UNAVAILABLE", "retryable": true})))
	status, _ := bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", status)
	var skipped bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT ai_precheck_skipped FROM bounties WHERE id=$1`, id).Scan(&skipped))
	assert.True(t, skipped)
	assert.Equal(t, 1, processed(t, pool, ev))

	unknown := uuid.New()
	err := h.Handle(ctx, resultRecord(t, unknown, eventTaskFailed,
		map[string]any{"task_id": ids.NewULID(), "task": "precheck", "error_code": "MODEL_UNAVAILABLE", "retryable": true}))
	require.True(t, kafka.IsPermanent(err), "%v", err)
	assert.Equal(t, 0, processed(t, pool, unknown))
}

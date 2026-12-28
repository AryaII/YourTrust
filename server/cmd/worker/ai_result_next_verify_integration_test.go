//go:build integration

package main

import (
	"context"
	"errors"
	"os"
	"sync"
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

// CI-D-016 (1): after B7 on a mode=ai bounty the ai-result-handler calls the NextVerify hook on the transaction that
// applies B7, with the next attempt and the pre-check's reasons. A hook error rolls B7 back with it.

// awaitingAIPrecheck writes a mode=ai bounty in ai_precheck whose AI taker has had returns earlier submissions sent
// back (B7), with its current submission seq returns+1; money as B1 leaves an AI bounty (no hold). Returns the bounty,
// the current submission and the AI user.
func awaitingAIPrecheck(t *testing.T, pool *pgxpool.Pool, returns int) (bountyID, subID, ai string) {
	t.Helper()
	const reward, fee = 100, 1
	ctx := context.Background()
	poster, ai := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "ai")
	claimID := testenv.NewClaim(t, pool, poster, false).ID
	bountyID = ids.NewULID()
	p := ledger.NewPoster(clock.Real{}, outbox.ProducerServer)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee,
			compensation_hold, hold_state, acceptance_criteria, status, deadline, submission_count, pre_check_count)
			VALUES ($1, $2, $3, $4, 'ai', $5, $6, 0, 'none', '请提供原始报道的链接和发布时间', 'ai_precheck',
			now() + interval '2 days', $7, $8)`,
			bountyID, claimID, poster, ai, reward, fee, returns+1, returns); err != nil {
			return err
		}
		for seq := 1; seq <= returns+1; seq++ {
			status := "fail"
			subID = ids.NewULID()
			if seq == returns+1 {
				status = "pending"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO bounty_submissions (id, bounty_id, taker_id, seq, evidence_refs, precheck_status)
				VALUES ($1, $2, $3, $4, '[{"stance":"support","body":"官方公告","source_url":"https://example.com/a"}]', $5)`,
				subID, bountyID, ai, seq, status); err != nil {
				return err
			}
		}
		if _, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), poster, reward+fee)); err != nil {
			return err
		}
		_, err := p.Post(ctx, tx, ledger.PublishPosting(bountyID, poster, reward, fee, 0))
		return err
	}))
	return bountyID, subID, ai
}

// nextVerifyCall is one call of the fake hook.
type nextVerifyCall struct {
	BountyID string
	Attempt  int
	Feedback []string
}

// fakeNextVerify records its calls and, as a3's hook does, records a new verify task on the bounty on the caller's
// transaction, so the test can see that the hook's write commits (or rolls back) with B7. fail makes it return an
// error after writing.
type fakeNextVerify struct {
	mu    sync.Mutex
	calls []nextVerifyCall
	tasks []string
	fail  error
}

func (f *fakeNextVerify) hook(ctx context.Context, tx pgx.Tx, bountyID string, attempt int, feedback []string) error {
	task := ids.NewULID()
	ok, err := bounty.RecordVerifyTask(ctx, tx, bountyID, task)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("verify task not recorded")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, nextVerifyCall{BountyID: bountyID, Attempt: attempt, Feedback: feedback})
	f.tasks = append(f.tasks, task)
	return f.fail
}

func precheckPayload(bountyID, subID string, round int, result string, reasons []string) map[string]any {
	return map[string]any{"task_id": ids.NewULID(), "bounty_id": bountyID, "submission_id": subID, "round": round,
		"result": result, "reasons": reasons, "model": "fake", "tokens_in": 1, "tokens_out": 1, "latency_ms": 1}
}

func verifyTaskColumn(t *testing.T, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var task *string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT ai_verify_task_id FROM bounties WHERE id=$1`, id).Scan(&task))
	if task == nil {
		return ""
	}
	return *task
}

// B7 on the first and on the second return: the hook is called once, with attempt 2 and 3 and the reasons of the
// event, on the same transaction (its task is on the bounty after commit); a redelivery calls it no more.
func TestFR_BT_11_HandlerNextVerifyAfterB7_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	for returns, attempt := range []int{2, 3} {
		f := &fakeNextVerify{}
		h := newResultHandler(pool)
		h.NextVerify = f.hook
		id, sub, ai := awaitingAIPrecheck(t, pool, returns)
		reasons := []string{"来源链接打不开", "未说明发布时间"}
		ev := uuid.New()
		rec := resultRecord(t, ev, eventPrecheckComplete, precheckPayload(id, sub, returns+1, "fail", reasons))
		require.NoError(t, h.Handle(ctx, rec))

		status, _ := bountyState(t, pool, id)
		assert.Equal(t, "in_progress", status, "B7 after %d returns", returns)
		require.Len(t, f.calls, 1, "after %d returns", returns)
		assert.Equal(t, nextVerifyCall{BountyID: id, Attempt: attempt, Feedback: reasons}, f.calls[0])
		assert.Equal(t, f.tasks[0], verifyTaskColumn(t, pool, id), "the hook's write committed with B7")
		var taker string
		require.NoError(t, pool.QueryRow(ctx, `SELECT taker_id FROM bounties WHERE id=$1`, id).Scan(&taker))
		assert.Equal(t, ai, taker)

		require.NoError(t, h.Handle(ctx, rec), "redelivery")
		assert.Len(t, f.calls, 1, "a redelivery requests no attempt")
	}
}

// Not called: B8b (the third return), B9 (pass) on an AI bounty, and B7 on a human bounty.
func TestFR_BT_11_HandlerNextVerifyNotCalled_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	f := &fakeNextVerify{}
	h := newResultHandler(pool)
	h.NextVerify = f.hook

	id, sub, _ := awaitingAIPrecheck(t, pool, bounty.PrecheckReturns)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventPrecheckComplete,
		precheckPayload(id, sub, bounty.PrecheckReturns+1, "fail", []string{"仍然没有原始来源"}))))
	status, _ := bountyState(t, pool, id)
	assert.Equal(t, "refunded", status, "B8b")

	id, sub, _ = awaitingAIPrecheck(t, pool, 0)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventPrecheckComplete,
		precheckPayload(id, sub, 1, "pass", []string{}))))
	status, _ = bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", status, "B9")

	id, sub = awaitingPrecheck(t, pool)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventPrecheckComplete,
		precheckPayload(id, sub, 1, "fail", []string{"来源不足"}))))
	status, _ = bountyState(t, pool, id)
	assert.Equal(t, "in_progress", status, "B7 on a human bounty")

	assert.Empty(t, f.calls)
}

// A hook error fails the transaction: B7, its event and outbox rows, the processed_events row and the hook's own
// write all roll back, and the error goes back to the consumer to retry. A nil hook lets B7 commit alone.
func TestFR_BT_11_HandlerNextVerifyErrorRollsBack_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	f := &fakeNextVerify{fail: errors.New("outbox down")}
	h := newResultHandler(pool)
	h.NextVerify = f.hook
	id, sub, _ := awaitingAIPrecheck(t, pool, 0)
	countRows := func() (n int) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM bounty_events WHERE bounty_id=$1)
			+ (SELECT count(*) FROM outbox_events WHERE aggregate_id=$1)`, id).Scan(&n))
		return n
	}
	before := countRows()
	ev := uuid.New()
	rec := resultRecord(t, ev, eventPrecheckComplete, precheckPayload(id, sub, 1, "fail", []string{"来源不足"}))
	err := h.Handle(ctx, rec)
	require.ErrorIs(t, err, f.fail)
	status, _ := bountyState(t, pool, id)
	assert.Equal(t, "ai_precheck", status)
	assert.Equal(t, before, countRows())
	assert.Equal(t, 0, processed(t, pool, ev))
	assert.Empty(t, verifyTaskColumn(t, pool, id), "the hook's write rolled back")

	h.NextVerify = nil
	require.NoError(t, h.Handle(ctx, rec), "the retry without a hook")
	status, _ = bountyState(t, pool, id)
	assert.Equal(t, "in_progress", status)
	assert.Equal(t, 1, processed(t, pool, ev))
}

// AGENTS.md §8: with a pool of 2 connections, 12 concurrent pre-check failures of AI bounties (two event ids of one
// result per bounty, six bounties) apply B7 once per bounty and call the hook once per bounty, without a deadlock:
// neither the handler nor the hook's bounty.RecordVerifyTask takes a second connection while the transaction is open.
func TestFR_BT_11_HandlerNextVerifyPoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	pool := testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(small.Close)
	f := &fakeNextVerify{}
	h := newResultHandler(small)
	h.NextVerify = f.hook
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var recs []kafka.Record
	bounties := map[string]bool{}
	for range 6 {
		id, sub, _ := awaitingAIPrecheck(t, pool, 0)
		bounties[id] = true
		p := precheckPayload(id, sub, 1, "fail", []string{"来源不足"})
		recs = append(recs, resultRecord(t, uuid.New(), eventPrecheckComplete, p),
			resultRecord(t, uuid.New(), eventPrecheckComplete, p))
	}
	var wg sync.WaitGroup
	for _, rec := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, h.Handle(ctx, rec))
		}()
	}
	wg.Wait()
	require.NoError(t, ctx.Err())

	require.Len(t, f.calls, 6)
	for _, c := range f.calls {
		assert.True(t, bounties[c.BountyID])
		assert.Equal(t, 2, c.Attempt)
	}
	for id := range bounties {
		status, _ := bountyState(t, pool, id)
		assert.Equal(t, "in_progress", status)
		assert.NotEmpty(t, verifyTaskColumn(t, pool, id))
	}
}

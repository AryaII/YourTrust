//go:build integration

package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-BT-11 part 2 (agent D, a3): the dispatcher's attempt 1, the verify results through the ai-result-handler, and
// the NextVerify hook after B7, against the real bounty module and UTrust AI (migration 0017).

// aiBounties publishes real mode=ai bounties (B1 through bounty.Service.Publish, money included) for one poster.
type aiBounties struct {
	t    *testing.T
	pool *pgxpool.Pool
	svc  *bounty.Service
	cfg  bounty.PublishConfig
	user string
	clm  string
}

func newAIBounties(t *testing.T, pool *pgxpool.Pool, n int) *aiBounties {
	t.Helper()
	ctx := context.Background()
	poster := testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false)
	svc := bounty.NewService(bounty.Deps{Pool: pool, Clock: clock.Real{},
		Directory: claimDir{claim: bounty.ClaimInfo{ID: c.ID, Title: c.Title, Domain: c.Domain}}})
	lp := ledger.NewPoster(clock.Real{}, outbox.ProducerServer)
	order, points := ids.NewULID(), int64(max(100, 20*n)) // topup_orders: 10–5000 yuan, 10 points each
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := lp.Post(ctx, tx, ledger.TopupPosting(order, poster, points))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO topup_orders (id, user_id, amount_cny, points, status, expires_at, paid_at, txn_id)
			VALUES ($1, $2, $3, $4, 'paid', now() + interval '30 minutes', now(), $5)`, order, poster, points/10, points, r.TxnID)
		return err
	}))
	cfg, err := svc.PublishConfig(ctx)
	require.NoError(t, err)
	return &aiBounties{t: t, pool: pool, svc: svc, cfg: cfg, user: poster, clm: c.ID}
}

// publish returns the bounty id and the stored envelope of its bounty.published.
func (a *aiBounties) publish(mode string) (string, []byte) {
	a.t.Helper()
	ctx := context.Background()
	var id string
	require.NoError(a.t, db.InTx(ctx, a.pool, func(tx pgx.Tx) error {
		d, err := a.svc.Publish(ctx, tx, a.cfg, a.user, bounty.PublishInput{ClaimID: a.clm, Reward: 10, Mode: mode,
			AcceptanceCriteria: "需要提供原始出处链接", Deadline: time.Now().Add(48 * time.Hour)}, time.Now())
		if err == nil {
			id = d.Bounty.Id
		}
		return err
	}))
	var src uuid.UUID
	require.NoError(a.t, a.pool.QueryRow(ctx, `SELECT id FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2`,
		id, eventBountyPublished).Scan(&src))
	return id, envelopeFromOutbox(a.t, a.pool, src)
}

// verifyTaskRow is one ai.verify_requested outbox row.
type verifyTaskRow struct {
	Producer string
	Payload  map[string]any
	TaskID   string
	Attempt  float64
}

func verifyTasksOf(t *testing.T, pool *pgxpool.Pool, bountyID string) []verifyTaskRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT payload FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		ORDER BY seq`, bountyID, eventVerifyRequest)
	require.NoError(t, err)
	defer rows.Close()
	var out []verifyTaskRow
	for rows.Next() {
		var b []byte
		require.NoError(t, rows.Scan(&b))
		var env struct {
			Producer string         `json:"producer"`
			Payload  map[string]any `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(b, &env))
		r := verifyTaskRow{Producer: env.Producer, Payload: env.Payload}
		r.TaskID, _ = env.Payload["task_id"].(string)
		r.Attempt, _ = env.Payload["attempt"].(float64)
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

func recordedVerifyTask(t *testing.T, pool *pgxpool.Pool, bountyID string) *string {
	t.Helper()
	var task *string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT ai_verify_task_id FROM bounties WHERE id=$1`, bountyID).Scan(&task))
	return task
}

func newVerifyResultHandler(pool *pgxpool.Pool) *aiResultHandler {
	clk := clock.Real{}
	svc := bounty.NewService(bounty.Deps{Pool: pool, Clock: clk})
	return &aiResultHandler{Pool: pool, Svc: svc, Clock: clk, Log: quietLog,
		Verify: &aiVerifyHandler{Svc: svc, Tx: processedTx{Pool: pool}, Clock: clk, AIUserID: adapters.AIUserID, Log: quietLog}}
}

func verifyOK(taskID, bountyID string) map[string]any {
	return map[string]any{"task_id": taskID, "bounty_id": bountyID, "status": "ok", "trace_id": ids.NewULID(),
		"model": "fake", "tokens_in": 10, "tokens_out": 5, "cost_micro_cny": 0,
		"evidence": []map[string]any{{"stance": "refute", "body": "公告原文写明了日期。", "source_url": "https://gov.example/n/1"}},
		"process": map[string]any{"steps": 3, "searches": 1, "sources_read": 1, "sources_used": 1,
			"sources_dropped": []any{}, "stopped_by": "finished", "duration_ms": 900}}
}

// dispatched publishes an AI bounty and runs it through the dispatcher; it returns the bounty and its attempt-1 task.
func dispatched(t *testing.T, a *aiBounties, d *aiDispatcher) (string, string) {
	t.Helper()
	id, env := a.publish(bounty.ModeAI)
	require.NoError(t, d.Handle(context.Background(), kafka.Record{Value: env}))
	got := verifyTasksOf(t, a.pool, id)
	require.Len(t, got, 1)
	return id, got[0].TaskID
}

// bounty.published (mode=ai) → one ai.verify_requested with attempt=1 and no feedback, its task recorded on the
// bounty in the same transaction; a redelivery writes nothing; a mode=human bounty gets none; a bounty that takes no
// task (unknown, or refunded while the dispatcher lagged) gets none either, and the event counts as processed.
func TestFR_BT_11_DispatchPublishedAIRecordsAttemptOne_Integration(t *testing.T) {
	pool := testenv.PG(t)
	a := newAIBounties(t, pool, 4)
	d := newDispatcher(pool)
	ctx := context.Background()

	id, env := a.publish(bounty.ModeAI)
	rec := kafka.Record{Value: env}
	require.NoError(t, d.Handle(ctx, rec))
	require.NoError(t, d.Handle(ctx, rec), "redelivery")
	got := verifyTasksOf(t, pool, id)
	require.Len(t, got, 1)
	assert.Equal(t, "worker", got[0].Producer)
	assert.ElementsMatch(t, []string{"task_id", "bounty_id", "attempt"}, keys(got[0].Payload), "no feedback on attempt 1")
	assert.Equal(t, id, got[0].Payload["bounty_id"])
	assert.EqualValues(t, 1, got[0].Attempt)
	require.True(t, ids.ValidULID(got[0].TaskID))
	require.NotNil(t, recordedVerifyTask(t, pool, id))
	assert.Equal(t, got[0].TaskID, *recordedVerifyTask(t, pool, id), "the task sent is the task recorded")

	human, henv := a.publish(bounty.ModeHuman)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: henv}))
	assert.Empty(t, verifyTasksOf(t, pool, human))
	assert.Nil(t, recordedVerifyTask(t, pool, human))

	// refunded before the dispatcher saw its publish (B3b through another task)
	gone, genv := a.publish(bounty.ModeAI)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		task := ids.NewULID()
		if ok, err := bounty.RecordVerifyTask(ctx, tx, gone, task); err != nil || !ok {
			return err
		}
		_, err := a.svc.FailVerifyTask(ctx, tx, task, time.Now())
		return err
	}))
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: genv}))
	assert.Empty(t, verifyTasksOf(t, pool, gone), "a refunded bounty takes no task")

	unknown := ids.NewULID()
	src := writeOutboxPublished(t, pool, unknown)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, src)}))
	assert.Empty(t, verifyTasksOf(t, pool, unknown))
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM processed_events WHERE consumer_group=$1 AND event_id=$2`,
		groupAITaskDispatcher, src).Scan(&n))
	assert.Equal(t, 1, n)
}

// writeOutboxPublished writes a bounty.published of mode=ai for a bounty that does not exist.
func writeOutboxPublished(t *testing.T, pool *pgxpool.Pool, bountyID string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	w := outbox.Writer{Producer: outbox.ProducerServer, Clock: clock.Real{}}
	var id uuid.UUID
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		id, err = w.Write(ctx, tx, outbox.Event{Topic: outbox.TopicBounty, EventType: eventBountyPublished,
			AggregateType: "bounty", AggregateID: bountyID, PartitionKey: bountyID,
			Payload: map[string]any{"bounty_id": bountyID, "claim_id": ids.NewULID(), "poster_id": ids.NewULID(),
				"reward": 100, "mode": "ai", "deadline": "2026-12-30T00:00:00Z", "compensation_hold": 0}})
		return err
	}))
	return id
}

// ai.verify_completed ok through the ai-result-handler: B2+B5 as UTrust AI with the process stored, once. The same
// event again writes nothing; the same result under another event_id is processed and ignored (the task was cleared).
func TestFR_BT_11_VerifyResultSubmitsAsTheAIUser_Integration(t *testing.T) {
	pool := testenv.PG(t)
	a := newAIBounties(t, pool, 1)
	d, h := newDispatcher(pool), newVerifyResultHandler(pool)
	ctx := context.Background()
	id, task := dispatched(t, a, d)

	ev := uuid.New()
	rec := resultRecord(t, ev, eventVerifyComplete, verifyOK(task, id))
	require.NoError(t, h.Handle(ctx, rec))
	status, version := bountyState(t, pool, id)
	assert.Equal(t, "ai_precheck", status)
	assert.Equal(t, 1, processed(t, pool, ev))
	var taker string
	var process []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT b.taker_id, s.ai_process FROM bounties b
		JOIN bounty_submissions s ON s.bounty_id = b.id WHERE b.id=$1`, id).Scan(&taker, &process))
	assert.Equal(t, adapters.AIUserID, taker)
	assert.JSONEq(t, `{"steps":3,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":900}`, string(process))
	assert.Nil(t, recordedVerifyTask(t, pool, id), "applied: the task is cleared (CI-A-030 (1))")

	require.NoError(t, h.Handle(ctx, rec), "redelivery")
	again := uuid.New()
	require.NoError(t, h.Handle(ctx, resultRecord(t, again, eventVerifyComplete, verifyOK(task, id))))
	s2, v2 := bountyState(t, pool, id)
	assert.Equal(t, status, s2)
	assert.Equal(t, version, v2, "nothing written twice")
	assert.Equal(t, 1, processed(t, pool, again))
	var subs int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id).Scan(&subs))
	assert.Equal(t, 1, subs)
}

// B3b through the handler: ai.verify_completed status=failed, the ai.task_failed of a verify task, and evidence that
// breaks the submission rules each refund the bounty; the result of a task that is not the recorded one changes
// nothing; a result naming another bounty than its task's is permanent and leaves no trace.
func TestFR_BT_11_VerifyFailuresRefund_Integration(t *testing.T) {
	pool := testenv.PG(t)
	a := newAIBounties(t, pool, 7)
	d, h := newDispatcher(pool), newVerifyResultHandler(pool)
	ctx := context.Background()

	failed, ft := dispatched(t, a, d)
	p := verifyOK(ft, failed)
	p["status"], p["evidence"] = "failed", []any{}
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, p)))
	s, _ := bountyState(t, pool, failed)
	assert.Equal(t, "refunded", s)

	engine, et := dispatched(t, a, d)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventTaskFailed,
		map[string]any{"task_id": et, "task": "verify", "error_code": "MODEL_UNAVAILABLE", "retryable": true})))
	s, _ = bountyState(t, pool, engine)
	assert.Equal(t, "refunded", s)

	empty, emt := dispatched(t, a, d)
	p = verifyOK(emt, empty)
	p["evidence"] = []map[string]any{{"stance": "support", "body": "x", "source_url": "ftp://a.example/"}}
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, p)))
	s, _ = bountyState(t, pool, empty)
	assert.Equal(t, "refunded", s, "evidence that breaks the submission rules is B3b (CI-A-028 (5))")

	// over the schema's limits too: refunded at once, not skipped (the reward would stay frozen until the deadline)
	for name, items := range map[string][]map[string]any{
		"11 items": func() []map[string]any {
			out := make([]map[string]any, 11)
			for i := range out {
				out[i] = map[string]any{"stance": "support", "body": "x", "source_url": "https://a.example/"}
			}
			return out
		}(),
		"body 1001 chars": {{"stance": "support", "body": strings.Repeat("字", 1001), "source_url": "https://a.example/"}},
	} {
		id, task := dispatched(t, a, d)
		p = verifyOK(task, id)
		p["evidence"] = items
		require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, p)), name)
		s, _ = bountyState(t, pool, id)
		assert.Equal(t, "refunded", s, name)
	}

	stale, st := dispatched(t, a, d)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error { // a newer task replaces it
		_, err := bounty.RecordVerifyTask(ctx, tx, stale, ids.NewULID())
		return err
	}))
	_, v0 := bountyState(t, pool, stale)
	ev := uuid.New()
	require.NoError(t, h.Handle(ctx, resultRecord(t, ev, eventVerifyComplete, verifyOK(st, stale))))
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventTaskFailed,
		map[string]any{"task_id": st, "task": "verify", "error_code": "MODEL_UNAVAILABLE", "retryable": true})))
	s, v1 := bountyState(t, pool, stale)
	assert.Equal(t, "open", s)
	assert.Equal(t, v0, v1, "an older attempt's result is ignored")
	assert.Equal(t, 1, processed(t, pool, ev))

	other, ot := dispatched(t, a, d)
	bad := uuid.New()
	err := h.Handle(ctx, resultRecord(t, bad, eventVerifyComplete, verifyOK(ot, stale)))
	require.True(t, kafka.IsPermanent(err), "%v", err)
	assert.Equal(t, 0, processed(t, pool, bad), "rolled back")
	s, _ = bountyState(t, pool, other)
	assert.Equal(t, "open", s)
}

// CI-D-016 (1): on the transaction that applies B7 to an AI bounty, NextVerify writes ai.verify_requested with
// attempt 2 and the pre-check's reasons as feedback, and records its task; then only that task's result applies (B5,
// no second take). The hook on a bounty that takes no task fails, so the B7 transaction rolls back with it.
func TestFR_BT_11_NextVerifyAfterB7_Integration(t *testing.T) {
	pool := testenv.PG(t)
	a := newAIBounties(t, pool, 2)
	d, h := newDispatcher(pool), newVerifyResultHandler(pool)
	ctx := context.Background()
	hook := verifyTasks{Clock: clock.Real{}, NewID: ids.NewULID}
	tm, err := a.svc.TimingConfig(ctx)
	require.NoError(t, err)

	id, first := dispatched(t, a, d)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, verifyOK(first, id))))
	var sub string
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM bounty_submissions WHERE bounty_id=$1`, id).Scan(&sub))
	reasons := []string{"来源不可核实", "证据与说法无关"}
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		got, err := a.svc.ApplyPrecheckResult(ctx, tx, tm, bounty.PrecheckResult{TaskID: ids.NewULID(), BountyID: id,
			SubmissionID: sub, Round: 1, Reasons: reasons, Model: "fake"}, time.Now())
		if err != nil {
			return err
		}
		require.Equal(t, "B7", got.Rule)
		return hook.NextVerify(ctx, tx, id, 2, reasons)
	}))
	tasks := verifyTasksOf(t, pool, id)
	require.Len(t, tasks, 2)
	next := tasks[1]
	assert.EqualValues(t, 2, next.Attempt)
	assert.Equal(t, []any{"来源不可核实", "证据与说法无关"}, next.Payload["feedback"])
	assert.Equal(t, "worker", next.Producer)
	require.NotNil(t, recordedVerifyTask(t, pool, id))
	assert.Equal(t, next.TaskID, *recordedVerifyTask(t, pool, id))
	s, _ := bountyState(t, pool, id)
	assert.Equal(t, "in_progress", s)

	_, v0 := bountyState(t, pool, id)
	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, verifyOK(first, id))))
	_, v1 := bountyState(t, pool, id)
	assert.Equal(t, v0, v1, "the first attempt's result again changes nothing")

	require.NoError(t, h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, verifyOK(next.TaskID, id))))
	s, _ = bountyState(t, pool, id)
	assert.Equal(t, "ai_precheck", s, "B5 of attempt 2")
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1 AND taker_id=$2`,
		id, adapters.AIUserID).Scan(&n))
	assert.Equal(t, 2, n)

	human, _ := a.publish(bounty.ModeHuman)
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error { return hook.NextVerify(ctx, tx, human, 2, reasons) })
	require.Error(t, err)
	assert.Empty(t, verifyTasksOf(t, pool, human), "rolled back")
}

// AGENTS.md §8: on a pool of 2 connections, 12 different AI bounties dispatched at once and the same publish handled
// 12 times at once, then 12 verify results at once (one per bounty) and one result handled 12 times at once: no
// deadlock, one task per bounty, one submission per bounty.
func TestFR_BT_11_VerifyPoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(small.Close)
	a := newAIBounties(t, small, 13)
	d, h := newDispatcher(small), newVerifyResultHandler(small)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := func(n int, fn func(i int) error) {
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, fn(i))
			}()
		}
		wg.Wait()
		require.NoError(t, ctx.Err())
	}

	bounties, envs := make([]string, 12), make([][]byte, 12)
	for i := range bounties {
		bounties[i], envs[i] = a.publish(bounty.ModeAI)
	}
	run(12, func(i int) error { return d.Handle(ctx, kafka.Record{Value: envs[i]}) })
	run(12, func(int) error { return d.Handle(ctx, kafka.Record{Value: envs[0]}) })
	tasks := make([]string, 12)
	for i, id := range bounties {
		got := verifyTasksOf(t, small, id)
		require.Len(t, got, 1)
		tasks[i] = got[0].TaskID
	}

	run(12, func(i int) error {
		return h.Handle(ctx, resultRecord(t, uuid.New(), eventVerifyComplete, verifyOK(tasks[i], bounties[i])))
	})
	same, st := dispatched(t, a, d)
	rec := resultRecord(t, uuid.New(), eventVerifyComplete, verifyOK(st, same))
	run(12, func(int) error { return h.Handle(ctx, rec) })
	for _, id := range append(bounties, same) {
		var n int
		require.NoError(t, small.QueryRow(ctx, `SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id).Scan(&n))
		assert.Equal(t, 1, n, id)
		s, _ := bountyState(t, small, id)
		assert.Equal(t, "ai_precheck", s, id)
	}
}

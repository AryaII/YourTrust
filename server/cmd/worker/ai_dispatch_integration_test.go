//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

var quietLog = slog.New(slog.NewJSONHandler(io.Discard, nil))

// submitted writes a bounty in ai_precheck with one pending submission of the given seq (the taker's n-th, CI-A-013
// (2)) and its bounty.submitted outbox row; it returns the bounty, the submission and the source event id.
func submitted(t *testing.T, pool *pgxpool.Pool, seq int) (bountyID, subID string, src uuid.UUID) {
	t.Helper()
	bountyID, subID = awaitingPrecheck(t, pool)
	// keep the shared database consistent: the bounty's submission_count equals the seq of its latest submission
	require.NoError(t, db.InTx(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `UPDATE bounty_submissions SET seq = $2 WHERE id = $1`, subID, seq); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `UPDATE bounties SET submission_count = $2 WHERE id = $1`, bountyID, seq)
		return err
	}))
	return bountyID, subID, writeSubmitted(t, pool, bountyID, subID, seq)
}

// writeSubmitted writes the bounty.submitted outbox row exactly as the bounty module does (topic, key, envelope).
func writeSubmitted(t *testing.T, pool *pgxpool.Pool, bountyID, subID string, seq int) uuid.UUID {
	t.Helper()
	ctx := logging.WithRequestID(context.Background(), "req-"+bountyID)
	w := outbox.Writer{Producer: outbox.ProducerServer, Clock: clock.Real{}}
	var id uuid.UUID
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		id, err = w.Write(ctx, tx, outbox.Event{Topic: outbox.TopicBounty, EventType: eventBountySubmitted,
			AggregateType: "bounty", AggregateID: bountyID, PartitionKey: bountyID,
			Payload: bountySubmitted{BountyID: bountyID, SubmissionID: subID, Seq: seq}})
		return err
	}))
	return id
}

// envelopeFromOutbox reads the stored envelope of the source event.
func envelopeFromOutbox(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) []byte {
	t.Helper()
	var b []byte
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT payload FROM outbox_events WHERE id = $1`, id).Scan(&b))
	return b
}

type taskRow struct {
	ID      uuid.UUID
	Topic   string
	Key     string
	Env     outbox.Envelope
	Payload precheckRequested
	Raw     map[string]any
	Headers map[string]string
}

// tasksFor returns the ai.precheck_requested outbox rows of a bounty.
func tasksFor(t *testing.T, pool *pgxpool.Pool, bountyID string) []taskRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, topic, partition_key, payload, headers FROM outbox_events
		WHERE aggregate_id = $1 AND event_type = $2 ORDER BY seq`, bountyID, eventPrecheckRequest)
	require.NoError(t, err)
	defer rows.Close()
	var out []taskRow
	for rows.Next() {
		var r taskRow
		var body, hdr []byte
		require.NoError(t, rows.Scan(&r.ID, &r.Topic, &r.Key, &body, &hdr))
		require.NoError(t, json.Unmarshal(body, &r.Env))
		require.NoError(t, json.Unmarshal(body, &r.Raw))
		p, _ := json.Marshal(r.Env.Payload)
		require.NoError(t, json.Unmarshal(p, &r.Payload))
		require.NoError(t, json.Unmarshal(hdr, &r.Headers))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// checkTask asserts the envelope and payload of events/schemas (envelope.v1 and the ai.precheck_requested branch).
func checkTask(t *testing.T, r taskRow, bountyID, subID string, round int, source uuid.UUID) {
	t.Helper()
	assert.Equal(t, topicAITasks, r.Topic)
	assert.Equal(t, bountyID, r.Key)
	assert.Equal(t, r.ID, r.Env.EventID)
	assert.NotEqual(t, source, r.Env.EventID, "a new event, not the source's id")
	assert.Equal(t, eventPrecheckRequest, r.Env.EventType)
	assert.EqualValues(t, 1, r.Env.EventVersion)
	assert.Equal(t, "bounty", r.Env.AggregateType)
	assert.Equal(t, bountyID, r.Env.AggregateID)
	assert.Equal(t, outbox.ProducerWorker, r.Env.Producer)
	require.NotNil(t, r.Env.RequestID)
	assert.Equal(t, "req-"+bountyID, *r.Env.RequestID)
	assert.ElementsMatch(t, []string{"event_id", "event_type", "event_version", "occurred_at", "aggregate_type",
		"aggregate_id", "request_id", "producer", "payload"}, keys(r.Raw))
	assert.ElementsMatch(t, []string{"task_id", "bounty_id", "submission_id", "round"}, keys(r.Raw["payload"].(map[string]any)))
	assert.True(t, ids.ValidULID(r.Payload.TaskID))
	assert.Equal(t, subID, r.Payload.SubmissionID)
	assert.Equal(t, bountyID, r.Payload.BountyID)
	assert.Equal(t, round, r.Payload.Round)
	assert.Equal(t, map[string]string{"event-type": eventPrecheckRequest, "event-version": "1",
		"x-request-id": "req-" + bountyID}, r.Headers)
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func newDispatcher(pool db.Beginner) *aiDispatcher {
	return &aiDispatcher{Pool: pool, Clock: clock.Real{}, NewID: ids.NewULID, Log: quietLog}
}

// Redelivery (the same Kafka record twice, as after a crash before the offset commit) writes one task; rounds 1–3 are
// the submission's seq (the taker's n-th submission, CI-A-013 (2)), unchanged.
func TestFR_BT_5_DispatchRedeliveryWritesOneTask_Integration(t *testing.T) {
	pool := testenv.PG(t)
	d := newDispatcher(pool)
	for _, seq := range []int{1, 2, 3} {
		b, sub, src := submitted(t, pool, seq)
		rec := kafka.Record{Value: envelopeFromOutbox(t, pool, src)}
		require.NoError(t, d.Handle(context.Background(), rec))
		require.NoError(t, d.Handle(context.Background(), rec))
		got := tasksFor(t, pool, b)
		require.Len(t, got, 1, "seq %d", seq)
		checkTask(t, got[0], b, sub, seq, src)
	}
}

// resultHandlerFailsTask sends an ai.task_failed of a pre-check task through the ai-result-handler and reports
// whether the bounty module found the task's submission: B9b applied, or the event refused as permanent.
func resultHandlerFailsTask(t *testing.T, pool *pgxpool.Pool, taskID string) error {
	t.Helper()
	return newResultHandler(pool).Handle(context.Background(), resultRecord(t, uuid.New(), eventTaskFailed,
		map[string]any{"task_id": taskID, "task": "precheck", "error_code": "MODEL_UNAVAILABLE", "retryable": true}))
}

// TestFR_BT_5_E54_DispatchRecordsTaskForTaskFailed_Integration (CI-A-013 (1)): the task the dispatcher writes is
// recorded on its submission in the same transaction, so the ai.task_failed of that task, which carries only the
// task_id, skips the pre-check (B9b) without any test-side RecordPrecheckTask.
func TestFR_BT_5_E54_DispatchRecordsTaskForTaskFailed_Integration(t *testing.T) {
	pool := testenv.PG(t)
	b, sub, src := submitted(t, pool, 1)
	require.NoError(t, newDispatcher(pool).Handle(context.Background(), kafka.Record{Value: envelopeFromOutbox(t, pool, src)}))
	tasks := tasksFor(t, pool, b)
	require.Len(t, tasks, 1)
	checkTask(t, tasks[0], b, sub, 1, src)

	require.NoError(t, resultHandlerFailsTask(t, pool, tasks[0].Payload.TaskID))
	status, _ := bountyState(t, pool, b)
	assert.Equal(t, "pending_acceptance", status)
	var skipped bool
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT ai_precheck_skipped FROM bounties WHERE id=$1`, b).Scan(&skipped))
	assert.True(t, skipped)
}

// A bounty.submitted whose submission cannot take a task (it has an outcome already, or another source event already
// gave it one, or it does not exist) writes no task, is recorded as processed and is not an error, so the offset is
// committed and no model budget is spent on a result nobody can apply.
func TestFR_BT_5_DispatchNoTaskWhenSubmissionTakesNone_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	d := newDispatcher(pool)
	processedHere := func(src uuid.UUID) int {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM processed_events WHERE consumer_group=$1 AND event_id=$2`,
			groupAITaskDispatcher, src).Scan(&n))
		return n
	}

	// outcome already stored, reached through the real path: dispatch, ai.task_failed, B9b; then a late source event
	b, sub, src := submitted(t, pool, 1)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, src)}))
	first := tasksFor(t, pool, b)
	require.Len(t, first, 1)
	require.NoError(t, resultHandlerFailsTask(t, pool, first[0].Payload.TaskID))
	status, _ := bountyState(t, pool, b)
	require.Equal(t, "pending_acceptance", status)
	late := writeSubmitted(t, pool, b, sub, 1)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, late)}))
	assert.Len(t, tasksFor(t, pool, b), 1, "no task after the outcome")
	assert.Equal(t, 1, processedHere(late))

	// a second source event for a submission that already has its task: still one task, the first one
	b2, sub2, src2 := submitted(t, pool, 2)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, src2)}))
	dup := writeSubmitted(t, pool, b2, sub2, 2)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, dup)}))
	got := tasksFor(t, pool, b2)
	require.Len(t, got, 1)
	checkTask(t, got[0], b2, sub2, 2, src2)
	assert.Equal(t, 1, processedHere(dup))

	// unknown submission
	b3 := ids.NewULID()
	src3 := writeSubmitted(t, pool, b3, ids.NewULID(), 1)
	require.NoError(t, d.Handle(ctx, kafka.Record{Value: envelopeFromOutbox(t, pool, src3)}))
	assert.Empty(t, tasksFor(t, pool, b3))
	assert.Equal(t, 1, processedHere(src3))
}

// AGENTS.md §8: on a pool of 2 connections, the same event handled 12 times at once, and 12 different source events
// of one submission handled at once: no deadlock, one task each, and that task is the one recorded on the submission.
func TestFR_BT_5_DispatchPoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(small.Close)
	d := newDispatcher(small)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := func(recs []kafka.Record) {
		var wg sync.WaitGroup
		for _, rec := range recs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, d.Handle(ctx, rec))
			}()
		}
		wg.Wait()
		require.NoError(t, ctx.Err())
	}

	b, _, src := submitted(t, small, 1)
	same := make([]kafka.Record, 12)
	for i := range same {
		same[i] = kafka.Record{Value: envelopeFromOutbox(t, small, src)}
	}
	run(same)
	assert.Len(t, tasksFor(t, small, b), 1)

	b2, sub2, _ := submitted(t, small, 1)
	distinct := make([]kafka.Record, 12)
	for i := range distinct {
		distinct[i] = kafka.Record{Value: envelopeFromOutbox(t, small, writeSubmitted(t, small, b2, sub2, 1))}
	}
	run(distinct)
	got := tasksFor(t, small, b2)
	require.Len(t, got, 1)
	require.NoError(t, resultHandlerFailsTask(t, small, got[0].Payload.TaskID), "the written task is the recorded one")
}

// --- end to end through the namespace's real Kafka ---

// passUntil runs relay passes until done() or 60 s, waiting while another relay holds the lock.
func passUntil(t *testing.T, r *kafka.Relay, done func(kafka.PassResult) bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		res, err := r.Pass(context.Background())
		require.NoError(t, err)
		if done(res) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("relay condition not reached after 60 s")
}

func status(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) string {
	t.Helper()
	var s string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT status FROM outbox_events WHERE id = $1`, id).Scan(&s))
	return s
}

// relayTestLockKey is the same number as in internal/platform/kafka's tests: every integration test that drives an
// outbox relay holds it, so parallel test packages never send (or mark sent) the rows another test is watching.
const relayTestLockKey int64 = 0x79742d72656c7474 // "yt-reltt"

func serializeRelayTests(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, relayTestLockKey)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, relayTestLockKey)
		conn.Release()
	})
}

// sink acknowledges every message without sending it, except those with key keep (used to clear other test
// packages' backlog while this test's rows stay pending).
type sink struct{ keep string }

func (s sink) Produce(_ context.Context, m []kafka.Message) []error {
	errs := make([]error, len(m))
	for i := range m {
		if m[i].Key == s.keep {
			errs[i] = context.DeadlineExceeded
		}
	}
	return errs
}
func (sink) Close() error { return nil }

// drainBacklog sends what parallel test packages left pending to the sink until one pass is not full, so the rows of
// key keep are in the first batch of a relay that fails everything.
func drainBacklog(t *testing.T, pool *pgxpool.Pool, keep string) {
	t.Helper()
	r := &kafka.Relay{Pool: pool, Producer: sink{keep: keep}, Log: quietLog}
	passUntil(t, r, func(res kafka.PassResult) bool { return res.Leader && res.Sent+res.Failed < kafka.MaxBatchMessages })
}

func attempts(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) int {
	t.Helper()
	var a int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT attempts FROM outbox_events WHERE id = $1`, id).Scan(&a))
	return a
}

// relayThroughOutage sends row id (key) first through an unreachable broker (it must stay pending and gain a failed
// attempt), then through the live one.
func relayThroughOutage(t *testing.T, pool *pgxpool.Pool, n ns.NS, live kafka.Producer, id uuid.UUID, key string) {
	t.Helper()
	drainBacklog(t, pool, key)
	before := attempts(t, pool, id)
	dead := kafka.NewWriter([]string{"127.0.0.1:1"})
	defer func() { _ = dead.Close() }()
	r := &kafka.Relay{Pool: pool, Producer: dead, NS: n, Log: quietLog}
	passUntil(t, r, func(kafka.PassResult) bool { return attempts(t, pool, id) > before })
	assert.Equal(t, "pending", status(t, pool, id), "Kafka down: the row waits")
	r.Producer = live
	passUntil(t, r, func(kafka.PassResult) bool { return status(t, pool, id) == "sent" })
}

// endOffsets returns the next offset of every partition of topic.
func endOffsets(t *testing.T, broker, topic string) map[int]int64 {
	t.Helper()
	conn, err := kgo.Dial("tcp", broker)
	require.NoError(t, err)
	defer conn.Close()
	parts, err := conn.ReadPartitions(topic)
	require.NoError(t, err)
	out := map[int]int64{}
	for _, p := range parts {
		lc, err := kgo.DialLeader(context.Background(), "tcp", broker, topic, p.ID)
		require.NoError(t, err)
		out[p.ID], err = lc.ReadLastOffset()
		_ = lc.Close()
		require.NoError(t, err)
	}
	return out
}

// readSince returns every message written to topic after from (offsets per partition).
func readSince(t *testing.T, broker, topic string, from map[int]int64) []kgo.Message {
	t.Helper()
	to := endOffsets(t, broker, topic)
	var out []kgo.Message
	for p, start := range from {
		if to[p] <= start {
			continue
		}
		r := kgo.NewReader(kgo.ReaderConfig{Brokers: []string{broker}, Topic: topic, Partition: p, MaxWait: 200 * time.Millisecond})
		require.NoError(t, r.SetOffset(start))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for {
			m, err := r.ReadMessage(ctx)
			require.NoError(t, err)
			out = append(out, m)
			if m.Offset+1 >= to[p] {
				break
			}
		}
		cancel()
		_ = r.Close()
	}
	return out
}

func bountyOf(v []byte) (eventType, bountyID string, eventID uuid.UUID) {
	var e struct {
		EventID   uuid.UUID `json:"event_id"`
		EventType string    `json:"event_type"`
		Payload   struct {
			BountyID string `json:"bounty_id"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(v, &e)
	return e.EventType, e.Payload.BountyID, e.EventID
}

// fetchMine fetches from f, letting c fully process (and commit) every other record, until the record of bountyID.
func fetchMine(t *testing.T, ctx context.Context, f kafka.Fetcher, c *kafka.Consumer, bountyID string) kafka.Record {
	t.Helper()
	for {
		r, err := f.Fetch(ctx)
		require.NoError(t, err, "the bounty.submitted record did not arrive")
		if typ, b, _ := bountyOf(r.Value); typ == eventBountySubmitted && b == bountyID {
			return r
		}
		require.NoError(t, c.Process(ctx, r))
	}
}

// A bounty.submitted outbox row ends as exactly one ai.precheck_requested on ai.tasks, through: a Kafka outage before
// bounty.events, a dispatcher that dies after its database commit but before its offset commit (the restarted
// dispatcher receives the record again and writes nothing), and a Kafka outage before ai.tasks.
func TestFR_BT_5_DispatchEndToEndRestartAndOutage_Integration(t *testing.T) {
	brokers := kafka.Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	n := ns.NS(os.Getenv("YT_NS"))
	live := kafka.NewWriter(brokers)
	t.Cleanup(func() { _ = live.Close() })
	tasksTopic := n.Topic(topicAITasks)
	before := endOffsets(t, brokers[0], tasksTopic)

	b, sub, src := submitted(t, pool, 2)
	relayThroughOutage(t, pool, n, live, src, b)

	d := newDispatcher(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	newConsumer := func(f kafka.Fetcher) *kafka.Consumer {
		return &kafka.Consumer{Group: groupAITaskDispatcher, Fetcher: f, Handle: d.Handle, Log: quietLog,
			Sleep: func(context.Context, time.Duration) error { return nil }}
	}

	// First life: apply the record, then die before committing its offset.
	f1 := kafka.NewReader(brokers, n.Topic(topicBountyEvents), n.Group(groupAITaskDispatcher))
	first := fetchMine(t, ctx, f1, newConsumer(f1), b)
	require.NoError(t, d.Handle(ctx, first))
	require.NoError(t, f1.Close())
	require.Len(t, tasksFor(t, pool, b), 1)

	// Second life: the same record comes back (same event_id); processing it writes nothing and commits.
	f2 := kafka.NewReader(brokers, n.Topic(topicBountyEvents), n.Group(groupAITaskDispatcher))
	c2 := newConsumer(f2)
	again := fetchMine(t, ctx, f2, c2, b)
	_, _, id1 := bountyOf(first.Value)
	_, _, id2 := bountyOf(again.Value)
	assert.Equal(t, src, id1)
	assert.Equal(t, id1, id2, "redelivered, not re-published")
	require.NoError(t, c2.Process(ctx, again))
	require.NoError(t, f2.Close())

	tasks := tasksFor(t, pool, b)
	require.Len(t, tasks, 1, "exactly one ai.precheck_requested outbox row")
	checkTask(t, tasks[0], b, sub, 2, src)

	relayThroughOutage(t, pool, n, live, tasks[0].ID, b)
	var mine []kgo.Message
	for _, m := range readSince(t, brokers[0], tasksTopic, before) {
		if _, bid, _ := bountyOf(m.Value); bid == b {
			mine = append(mine, m)
		}
	}
	// Strict on purpose: this path has no crash between ack and commit, so even the Kafka record count is one. The
	// only allowed duplicate (same event_id after such a crash) is proven by
	// TestNfrMq_RelayRestartAfterAckResendsIdenticalBytes_Integration.
	require.Len(t, mine, 1, "exactly one message on ai.tasks")
	typ, _, eid := bountyOf(mine[0].Value)
	assert.Equal(t, eventPrecheckRequest, typ)
	assert.Equal(t, tasks[0].ID, eid)
	assert.Equal(t, b, string(mine[0].Key))
	hdr := map[string]string{}
	for _, h := range mine[0].Headers {
		hdr[h.Key] = string(h.Value)
	}
	assert.Equal(t, eventPrecheckRequest, hdr["event-type"])
	assert.Equal(t, "req-"+b, hdr["x-request-id"])
}

// A record that can never be a valid event is handled once (no retry), writes nothing, and its offset is committed
// so it does not block the partition (the dead-letter queue that should keep it is M5).
func TestFR_BT_5_DispatchMalformedRecordIsSkipped_Integration(t *testing.T) {
	pool := testenv.PG(t)
	key := ids.NewULID()
	bad := `{"event_id":"` + uuid.NewString() + `","event_type":"bounty.submitted","payload":{"bounty_id":"` + key + `","seq":9}}`
	rec := kafka.Record{Topic: "bounty.events", Partition: 0, Offset: 42, Key: []byte(key), Value: []byte(bad)}
	f := &commitRecorder{}
	calls := 0
	d := newDispatcher(pool)
	c := &kafka.Consumer{Group: groupAITaskDispatcher, Fetcher: f, Log: quietLog,
		Handle: func(ctx context.Context, r kafka.Record) error { calls++; return d.Handle(ctx, r) },
		Sleep:  func(context.Context, time.Duration) error { t.Fatal("no retry for a malformed record"); return nil }}
	require.NoError(t, c.Process(context.Background(), rec))
	assert.Equal(t, 1, calls)
	assert.Equal(t, []int64{42}, f.offsets)
	assert.Empty(t, tasksFor(t, pool, key))
}

// bounty.published with mode=ai becomes exactly one ai.verify_requested, also when redelivered; mode=human writes
// nothing.
func TestFR_BT_5_DispatchPublishedAIBecomesOneVerifyRequested_Integration(t *testing.T) {
	pool := testenv.PG(t)
	d := newDispatcher(pool)
	ctx := logging.WithRequestID(context.Background(), "req-pub")
	w := outbox.Writer{Producer: outbox.ProducerServer, Clock: clock.Real{}}
	publish := func(bountyID, mode string) []byte {
		var id uuid.UUID
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			var err error
			id, err = w.Write(ctx, tx, outbox.Event{Topic: outbox.TopicBounty, EventType: eventBountyPublished,
				AggregateType: "bounty", AggregateID: bountyID, PartitionKey: bountyID,
				Payload: map[string]any{"bounty_id": bountyID, "claim_id": ids.NewULID(), "poster_id": ids.NewULID(),
					"reward": 100, "mode": mode, "deadline": "2026-12-30T00:00:00Z", "compensation_hold": 0}})
			return err
		}))
		return envelopeFromOutbox(t, pool, id)
	}
	verifyRows := func(bountyID string) []map[string]any {
		rows, err := pool.Query(context.Background(), `SELECT payload FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`,
			bountyID, eventVerifyRequest)
		require.NoError(t, err)
		defer rows.Close()
		var out []map[string]any
		for rows.Next() {
			var b []byte
			require.NoError(t, rows.Scan(&b))
			var m map[string]any
			require.NoError(t, json.Unmarshal(b, &m))
			out = append(out, m)
		}
		return out
	}

	ai := ids.NewULID()
	v := publish(ai, "ai")
	require.NoError(t, d.Handle(context.Background(), kafka.Record{Value: v}))
	require.NoError(t, d.Handle(context.Background(), kafka.Record{Value: v}))
	got := verifyRows(ai)
	require.Len(t, got, 1)
	assert.Equal(t, "worker", got[0]["producer"])
	assert.Equal(t, "bounty", got[0]["aggregate_type"])
	assert.Equal(t, ai, got[0]["aggregate_id"])
	assert.Equal(t, "req-pub", got[0]["request_id"])
	p := got[0]["payload"].(map[string]any)
	assert.ElementsMatch(t, []string{"task_id", "bounty_id"}, keys(p))
	assert.Equal(t, ai, p["bounty_id"])
	assert.True(t, ids.ValidULID(p["task_id"].(string)))

	human := ids.NewULID()
	require.NoError(t, d.Handle(context.Background(), kafka.Record{Value: publish(human, "human")}))
	assert.Empty(t, verifyRows(human))
}

type commitRecorder struct{ offsets []int64 }

func (c *commitRecorder) Fetch(ctx context.Context) (kafka.Record, error) {
	<-ctx.Done()
	return kafka.Record{}, ctx.Err()
}
func (c *commitRecorder) Commit(_ context.Context, r kafka.Record) error {
	c.offsets = append(c.offsets, r.Offset)
	return nil
}
func (c *commitRecorder) Close() error { return nil }

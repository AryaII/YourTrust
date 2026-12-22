//go:build integration

package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// Other packages' integration tests share this database and leave pending outbox rows; every assertion below is
// filtered by the aggregate ids this test wrote, and the relay is driven until those rows are sent.

var quiet = slog.New(slog.NewJSONHandler(io.Discard, nil))

// fakeProducer acknowledges and records every message.
type fakeProducer struct {
	mu    sync.Mutex
	sent  []Message
	calls int
}

func (p *fakeProducer) Produce(_ context.Context, msgs []Message) []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.sent = append(p.sent, msgs...)
	return make([]error, len(msgs))
}
func (p *fakeProducer) Close() error { return nil }

type testEvent struct {
	N int `json:"n"`
}

// writeRows inserts n bounty.status_changed-shaped outbox rows per aggregate, in order, one transaction each.
func writeRows(t *testing.T, pool *pgxpool.Pool, aggs []string, n int) []uuid.UUID {
	t.Helper()
	ctx := context.Background()
	w := outbox.Writer{Producer: outbox.ProducerServer, Clock: clock.Real{}}
	var out []uuid.UUID
	for i := 0; i < n; i++ {
		for _, a := range aggs {
			require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
				id, err := w.Write(ctx, tx, outbox.Event{Topic: outbox.TopicBounty, EventType: "test.relayed",
					AggregateType: "bounty", AggregateID: a, PartitionKey: a, Payload: testEvent{N: i}})
				out = append(out, id)
				return err
			}))
		}
	}
	return out
}

func rowState(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (status string, attempts int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT status, attempts FROM outbox_events WHERE id = $1`, id).Scan(&status, &attempts))
	return status, attempts
}

// drain runs passes until every id is sent (other relays in parallel test processes may hold the lock for a while).
func drain(t *testing.T, r *Relay, pool *pgxpool.Pool, want []uuid.UUID) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		_, err := r.Pass(context.Background())
		require.NoError(t, err)
		var pending int
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT count(*) FROM outbox_events WHERE id = ANY($1) AND status = 'pending'`, want).Scan(&pending))
		if pending == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("rows still pending after 60 s")
}

// mine returns the recorded messages of these aggregates, in send order, decoded.
func mine(p *fakeProducer, aggs []string) []outbox.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	set := map[string]bool{}
	for _, a := range aggs {
		set[a] = true
	}
	var out []outbox.Envelope
	for _, m := range p.sent {
		if !set[m.Key] {
			continue
		}
		var e outbox.Envelope
		if json.Unmarshal(m.Value, &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// drainBacklog sends what parallel test packages left pending to a sink until one pass is not full, so rows written
// next are in the first batch of a relay that fails everything (a real broker outage).
func drainBacklog(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	passUntil(t, newRelay(pool, &fakeProducer{}), func(res PassResult) bool { return res.Leader && res.Sent < MaxBatchMessages })
}

// allAttempted reports whether every row is still pending with at least one failed attempt.
func allAttempted(t *testing.T, pool *pgxpool.Pool, rows []uuid.UUID) bool {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox_events
		WHERE id = ANY($1) AND status = 'pending' AND attempts >= 1`, rows).Scan(&n))
	return n == len(rows)
}

// passUntil runs passes until done() or 60 s, waiting while another relay holds the lock. A pass that fails
// (by design, during an outage) is not an error here.
func passUntil(t *testing.T, r *Relay, done func(PassResult) bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		res, err := r.Pass(context.Background())
		require.NoError(t, err)
		if done(res) {
			return
		}
		if !res.Leader {
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatal("condition not reached after 60 s")
}

// insertRaw writes an outbox row by hand (shapes the outbox writer never produces).
func insertRaw(t *testing.T, pool *pgxpool.Pool, agg string, payload, headers string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(), `INSERT INTO outbox_events
		(id, aggregate_type, aggregate_id, event_type, topic, partition_key, payload, headers)
		VALUES ($1, 'bounty', $2, 'test.relayed', 'bounty.events', $3, $4::jsonb, $5::jsonb)`, id, agg, agg, payload, headers)
	require.NoError(t, err)
	return id
}

// One row that can never be sent (too large, or headers that do not decode) does not stall the rows around it.
func TestNfrMq_RelayBadRowDoesNotStallOthers_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	big, odd, ok := ids.NewULID(), ids.NewULID(), ids.NewULID()
	bigID := insertRaw(t, pool, big, `{"blob":"`+strings.Repeat("x", MaxBatchBytes+1)+`"}`, `{}`)
	oddID := insertRaw(t, pool, odd, `{"n":1}`, `{"event-version":1}`) // a number where a string is expected
	okRows := writeRows(t, pool, []string{ok}, 2)
	p := &fakeProducer{}
	r := newRelay(pool, p)
	drain(t, r, pool, okRows)
	passUntil(t, r, func(PassResult) bool { return allAttempted(t, pool, []uuid.UUID{oddID}) })
	s, a := rowState(t, pool, bigID)
	assert.Equal(t, "pending", s)
	assert.Equal(t, 0, a, "never claimed")
	s, _ = rowState(t, pool, oddID)
	assert.Equal(t, "pending", s)
	assert.Len(t, mine(p, []string{ok}), 2)
	assert.Empty(t, mine(p, []string{big, odd}))
	_, err := pool.Exec(context.Background(), `DELETE FROM outbox_events WHERE id = ANY($1)`, []uuid.UUID{bigID, oddID})
	require.NoError(t, err)
}

// cancellingProducer acknowledges the batch and then cancels the pass's context, as SIGTERM would.
type cancellingProducer struct {
	fakeProducer
	cancel context.CancelFunc
}

func (p *cancellingProducer) Produce(ctx context.Context, msgs []Message) []error {
	errs := p.fakeProducer.Produce(ctx, msgs)
	p.cancel()
	return errs
}

// Shutdown right after Kafka acknowledged: the rows are still marked sent (no re-send on the next start).
func TestNfrMq_RelayShutdownAfterAckStillMarksSent_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	agg := ids.NewULID()
	rows := writeRows(t, pool, []string{agg}, 1)
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
		ctx, cancel := context.WithCancel(context.Background())
		p := &cancellingProducer{cancel: cancel}
		_, err := newRelay(pool, p).Pass(ctx)
		cancel()
		require.NoError(t, err)
		if len(mine(&p.fakeProducer, []string{agg})) == 1 {
			s, _ := rowState(t, pool, rows[0])
			assert.Equal(t, "sent", s)
			return
		}
	}
	t.Fatal("row never relayed")
}

func newRelay(pool db.Beginner, p Producer) *Relay {
	return &Relay{Pool: pool, Producer: p, NS: ns.NS("t"), Log: quiet}
}

// Kafka down: every pass fails, rows stay pending with attempts counted; Kafka back: each row is sent exactly once,
// in order per key, with namespaced topic, key = partition_key and the outbox headers.
func TestNfrMq_RelayKafkaOutageLosesNothing_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	aggs := []string{ids.NewULID(), ids.NewULID()}
	rows := writeRows(t, pool, aggs, 3)
	// Kafka refuses these keys (the backlog of parallel test packages still drains, so our rows reach the batch).
	p := &partialProducer{bad: map[string]bool{aggs[0]: true, aggs[1]: true}}
	r := newRelay(pool, p)
	passUntil(t, r, func(PassResult) bool { return allAttempted(t, pool, rows) })
	for i := 0; i < 3; i++ { // a longer outage: more passes, still nothing lost or sent
		passUntil(t, r, func(res PassResult) bool { return res.Leader })
	}
	for _, id := range rows {
		s, a := rowState(t, pool, id)
		assert.Equal(t, "pending", s)
		assert.GreaterOrEqual(t, a, 1, "a failed produce counts an attempt")
	}
	assert.Empty(t, mine(&p.fakeProducer, aggs))

	p.mu.Lock()
	p.bad = nil
	p.mu.Unlock()
	drain(t, r, pool, rows)
	got := mine(&p.fakeProducer, aggs)
	require.Len(t, got, 6, "each row exactly once")
	seen := map[uuid.UUID]int{}
	order := map[string][]int{}
	for _, e := range got {
		seen[e.EventID]++
		b, _ := json.Marshal(e.Payload)
		var te testEvent
		require.NoError(t, json.Unmarshal(b, &te))
		order[e.AggregateID] = append(order[e.AggregateID], te.N)
	}
	for _, id := range rows {
		assert.Equal(t, 1, seen[id])
	}
	for _, a := range aggs {
		assert.Equal(t, []int{0, 1, 2}, order[a], "per-key order kept")
	}
	p.mu.Lock()
	for _, m := range p.sent {
		if m.Key == aggs[0] {
			assert.Equal(t, "t.bounty.events", m.Topic)
			assert.Equal(t, "test.relayed", m.Headers["event-type"])
			assert.Equal(t, "1", m.Headers["event-version"])
		}
	}
	p.mu.Unlock()
}

// partialProducer fails every message whose key is in bad (one partition down), acknowledges the others.
type partialProducer struct {
	fakeProducer
	bad map[string]bool
}

func (p *partialProducer) Produce(_ context.Context, msgs []Message) []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]error, len(msgs))
	for i, m := range msgs {
		if p.bad[m.Key] {
			out[i] = errors.New("partition leader not available")
			continue
		}
		p.sent = append(p.sent, m)
	}
	return out
}

func TestNfrMq_RelayPartialFailureKeepsOnlyUnacknowledgedRowsPending_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	ok, bad := ids.NewULID(), ids.NewULID()
	okRows := writeRows(t, pool, []string{ok}, 2)
	badRows := writeRows(t, pool, []string{bad}, 2)
	p := &partialProducer{bad: map[string]bool{bad: true}}
	r := newRelay(pool, p)
	drain(t, r, pool, okRows)
	for _, id := range badRows {
		s, a := rowState(t, pool, id)
		assert.Equal(t, "pending", s)
		assert.GreaterOrEqual(t, a, 1)
	}
	p.mu.Lock()
	p.bad = nil
	p.mu.Unlock()
	drain(t, r, pool, badRows)
	assert.Len(t, mine(&p.fakeProducer, []string{ok, bad}), 4)
}

// crashPool simulates the process dying after Kafka acknowledged a batch but before the transaction committed: once
// the producer has acknowledged a message with key victim, the next commit is turned into a rollback. Other batches
// (the backlog of parallel test packages) commit normally, so the test does not depend on that backlog.
type crashPool struct {
	pool   *pgxpool.Pool
	victim string
	mu     sync.Mutex
	armed  bool
	done   bool
}
type crashTx struct {
	pgx.Tx
	c *crashPool
}

func (c *crashPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := c.pool.Begin(ctx)
	return crashTx{tx, c}, err
}
func (t crashTx) Commit(ctx context.Context) error {
	t.c.mu.Lock()
	crash := t.c.armed && !t.c.done
	t.c.done = t.c.done || crash
	t.c.mu.Unlock()
	if !crash {
		return t.Tx.Commit(ctx)
	}
	_ = t.Tx.Rollback(ctx)
	return errors.New("killed before commit")
}

type armingProducer struct {
	fakeProducer
	c *crashPool
}

func (p *armingProducer) Produce(ctx context.Context, msgs []Message) []error {
	errs := p.fakeProducer.Produce(ctx, msgs)
	for i, m := range msgs {
		if m.Key == p.c.victim && errs[i] == nil {
			p.c.mu.Lock()
			p.c.armed = true
			p.c.mu.Unlock()
		}
	}
	return errs
}

// The only duplicate the relay can produce: after a crash between the broker's ack and the commit, the next pass
// sends the row again, byte for byte (same event_id), so a consumer deduping on event_id sees one event.
func TestNfrMq_RelayRestartAfterAckResendsIdenticalBytes_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	agg := ids.NewULID()
	rows := writeRows(t, pool, []string{agg}, 1)
	cp := &crashPool{pool: pool, victim: agg}
	p := &armingProducer{c: cp}
	crashed := newRelay(cp, p)
	var crashErr error
	deadline := time.Now().Add(30 * time.Second)
	for crashErr == nil && time.Now().Before(deadline) {
		_, crashErr = crashed.Pass(context.Background())
		time.Sleep(10 * time.Millisecond)
	}
	require.ErrorContains(t, crashErr, "killed before commit")
	require.Len(t, mine(&p.fakeProducer, []string{agg}), 1, "Kafka had acknowledged the row")
	s, _ := rowState(t, pool, rows[0])
	assert.Equal(t, "pending", s, "the crash rolled the mark back")

	drain(t, newRelay(pool, &p.fakeProducer), pool, rows)
	var vals [][]byte
	p.mu.Lock()
	for _, m := range p.sent {
		if m.Key == agg {
			vals = append(vals, m.Value)
		}
	}
	p.mu.Unlock()
	require.Len(t, vals, 2)
	assert.Equal(t, vals[0], vals[1])
}

// Only one relay works at a time: while another session holds the relay lock, a pass claims and sends nothing.
func TestNfrMq_RelaySingleLeader_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	agg := ids.NewULID()
	rows := writeRows(t, pool, []string{agg}, 1)
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	require.NoError(t, err)
	var got bool
	for i := 0; i < 500 && !got; i++ {
		require.NoError(t, holder.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, relayLockKey).Scan(&got))
		if !got {
			time.Sleep(20 * time.Millisecond)
		}
	}
	require.True(t, got)
	p := &fakeProducer{}
	res, err := newRelay(pool, p).Pass(ctx)
	require.NoError(t, err)
	assert.False(t, res.Leader)
	assert.Equal(t, 0, p.calls)
	require.NoError(t, holder.Rollback(ctx))
	drain(t, newRelay(pool, p), pool, rows)
	assert.Len(t, mine(p, []string{agg}), 1)
}

// AGENTS.md §8: 12 concurrent relays on a pool of 2 connections finish, and every row is sent exactly once.
func TestNfrMq_RelayPoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	serializeRelayTests(t, testenv.PG(t)) // the lock uses the big pool, not one of the two connections under test
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(small.Close)
	aggs := []string{ids.NewULID(), ids.NewULID(), ids.NewULID()}
	rows := writeRows(t, small, aggs, 10)
	p := &fakeProducer{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := newRelay(small, p)
			for j := 0; j < 40 && ctx.Err() == nil; j++ {
				if _, err := r.Pass(ctx); err != nil {
					t.Errorf("pass: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	require.NoError(t, ctx.Err(), "no deadlock")
	drain(t, newRelay(small, p), small, rows)
	count := map[uuid.UUID]int{}
	for _, e := range mine(p, aggs) {
		count[e.EventID]++
	}
	require.Len(t, count, 30)
	for _, id := range rows {
		assert.Equal(t, 1, count[id], "row %s", id)
	}
}

// Real broker: rows go to an unreachable broker first (a real kafka-go failure), then to the namespace's broker.
func TestNfrMq_RelayRealKafkaOutageThenRecovery_Integration(t *testing.T) {
	brokers := Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	drainBacklog(t, pool)
	agg := ids.NewULID()
	rows := writeRows(t, pool, []string{agg}, 2)
	n := ns.NS(os.Getenv("YT_NS"))

	dead := NewWriter([]string{"127.0.0.1:1"})
	t.Cleanup(func() { _ = dead.Close() })
	r := &Relay{Pool: pool, Producer: dead, NS: n, Log: quiet}
	passUntil(t, r, func(PassResult) bool { return allAttempted(t, pool, rows) })
	for _, id := range rows {
		s, a := rowState(t, pool, id)
		assert.Equal(t, "pending", s)
		assert.GreaterOrEqual(t, a, 1)
	}

	live := NewWriter(brokers)
	t.Cleanup(func() { _ = live.Close() })
	r.Producer = live
	drain(t, r, pool, rows)
	for _, id := range rows {
		s, _ := rowState(t, pool, id)
		assert.Equal(t, "sent", s)
	}
}

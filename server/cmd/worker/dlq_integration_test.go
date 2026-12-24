//go:build integration

package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// oneRecord is a Fetcher that hands out its records once each and then blocks until ctx ends.
type oneRecord struct {
	recs    []kafka.Record
	commits []kafka.Record
}

func (f *oneRecord) Fetch(ctx context.Context) (kafka.Record, error) {
	if len(f.recs) == 0 {
		<-ctx.Done()
		return kafka.Record{}, ctx.Err()
	}
	r := f.recs[0]
	f.recs = f.recs[1:]
	return r, nil
}
func (f *oneRecord) Commit(_ context.Context, r kafka.Record) error {
	f.commits = append(f.commits, r)
	return nil
}
func (f *oneRecord) Close() error { return nil }

// keepProducer acknowledges every message and keeps it.
type keepProducer struct{ got []kafka.Message }

func (p *keepProducer) Produce(_ context.Context, msgs []kafka.Message) []error {
	p.got = append(p.got, msgs...)
	return make([]error, len(msgs))
}
func (p *keepProducer) Close() error { return nil }

func noSleep(context.Context, time.Duration) error { return nil }

// trace counts what the bounty wrote: status rows, outbox rows and ledger transactions of the bounty.
type trace struct{ events, outbox, txns int }

func traceOf(t *testing.T, pool *pgxpool.Pool, bountyID string) trace {
	t.Helper()
	var tr trace
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM bounty_events WHERE bounty_id=$1),
		(SELECT count(*) FROM outbox_events WHERE aggregate_id=$1),
		(SELECT count(*) FROM ledger_txns WHERE ref_id=$1)`, bountyID).Scan(&tr.events, &tr.outbox, &tr.txns))
	return tr
}

// flaky fails the first n runs with a transient error (the database is down), then calls h.
func flaky(n int, h kafka.Handler) kafka.Handler {
	runs := 0
	return func(ctx context.Context, r kafka.Record) error {
		runs++
		if runs <= n {
			return errors.New("connect: connection refused")
		}
		return h(ctx, r)
	}
}

func asRecord(m kafka.Message, partition int, offset int64) kafka.Record {
	return kafka.Record{Topic: m.Topic, Partition: partition, Offset: offset, Key: []byte(m.Key), Value: m.Value, Headers: m.Headers}
}

func precheckPass(t *testing.T, topic, bountyID, subID string) kafka.Record {
	r := resultRecord(t, uuid.New(), eventPrecheckComplete, map[string]any{"task_id": ids.NewULID(), "bounty_id": bountyID,
		"submission_id": subID, "round": 1, "result": "pass", "reasons": []string{}, "model": "fake", "tokens_in": 1,
		"tokens_out": 1, "latency_ms": 1})
	r.Topic, r.Key = topic, []byte(bountyID)
	r.Headers = map[string]string{"event-type": eventPrecheckComplete}
	return r
}

// TestNfrMq_DeadLetteredResultAppliesOnceAfterReplay_Integration: the database is down for longer than the three
// retries, so an ai.precheck_completed goes to ai.results.dlq and its offset is committed while the bounty stays in
// ai_precheck (nothing applied, nothing lost). After the fix, the replayed message applies B9 once; replaying it a
// second time (or the redelivery of the replay) writes nothing: one status row, one outbox row, no ledger row.
func TestNfrMq_DeadLetteredResultAppliesOnceAfterReplay_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	h := newResultHandler(pool)
	id, sub := awaitingPrecheck(t, pool)
	before := traceOf(t, pool, id)

	src := &oneRecord{recs: []kafka.Record{precheckPass(t, "a1.ai.results", id, sub)}}
	dlq := &keepProducer{}
	c := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: src, Handle: flaky(4, h.Handle), Log: quietLog, Sleep: noSleep, DLQ: dlq}
	r, err := src.Fetch(ctx)
	require.NoError(t, err)
	require.NoError(t, c.Process(ctx, r))
	require.Len(t, dlq.got, 1)
	assert.Equal(t, "a1.ai.results.dlq", dlq.got[0].Topic)
	assert.Equal(t, "4", dlq.got[0].Headers[kafka.HeaderAttempts])
	require.Len(t, src.commits, 1, "the source offset moves on once the dead letter is stored")
	status, _ := bountyState(t, pool, id)
	assert.Equal(t, "ai_precheck", status)
	assert.Equal(t, before, traceOf(t, pool, id))

	// make dlq-replay: copy back, then the consumer (database up again) applies it.
	back := &keepProducer{}
	n, err := (&kafka.Replayer{Fetcher: &oneRecord{recs: []kafka.Record{asRecord(dlq.got[0], 0, 0)}}, Producer: back,
		Log: quietLog, Idle: 10 * time.Millisecond}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Len(t, back.got, 1)
	assert.Equal(t, "a1.ai.results", back.got[0].Topic)
	assert.Equal(t, "a1.ai.results.dlq/0/0", back.got[0].Headers[kafka.HeaderReplayedFrom])

	ok := &kafka.Consumer{Group: groupAIResultHandler, Handle: h.Handle, Log: quietLog, Sleep: noSleep, DLQ: dlq}
	for i := range 2 { // the replayed message, then the same message again (replayed twice, or redelivered)
		f := &oneRecord{}
		ok.Fetcher = f
		require.NoError(t, ok.Process(ctx, asRecord(back.got[0], 0, int64(i))))
		require.Len(t, f.commits, 1)
	}
	require.Len(t, dlq.got, 1, "nothing dead-lettered again")
	status, _ = bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", status)
	after := traceOf(t, pool, id)
	assert.Equal(t, before.events+1, after.events, "B9 written once")
	assert.Equal(t, before.outbox+1, after.outbox, "one bounty.status_changed")
	assert.Equal(t, before.txns, after.txns, "no posting")
}

func headerMap(hs []kgo.Header) map[string]string {
	out := make(map[string]string, len(hs))
	for _, h := range hs {
		out[h.Key] = string(h.Value)
	}
	return out
}

// mine returns the one message with key among msgs.
func mine(t *testing.T, msgs []kgo.Message, key string) kgo.Message {
	t.Helper()
	var found []kgo.Message
	for _, m := range msgs {
		if string(m.Key) == key {
			found = append(found, m)
		}
	}
	require.Len(t, found, 1, "messages with key %s", key)
	return found[0]
}

// TestNfrMq_DeadLetterAndReplayRealKafka_Integration: the same round trip through the namespace's broker: the dead
// letter lands in <ns>.ai.results.dlq with its key, value, original headers and x-error / x-attempts; the replay lands
// in <ns>.ai.results with the original headers and without the dead-letter ones; the handler applies it once.
func TestNfrMq_DeadLetterAndReplayRealKafka_Integration(t *testing.T) {
	brokers := kafka.Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	pool := testenv.PG(t)
	ctx := context.Background()
	n := ns.NS(os.Getenv("YT_NS"))
	topic := n.Topic(topicAIResults)
	dlqTopic := topic + kafka.DLQSuffix
	w := kafka.NewWriter(brokers)
	t.Cleanup(func() { _ = w.Close() })
	h := newResultHandler(pool)
	id, sub := awaitingPrecheck(t, pool)
	orig := precheckPass(t, topic, id, sub)

	dlqFrom := endOffsets(t, brokers[0], dlqTopic)
	c := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: &oneRecord{}, Handle: flaky(4, h.Handle), Log: quietLog, Sleep: noSleep, DLQ: w}
	require.NoError(t, c.Process(ctx, orig))
	dl := mine(t, readSince(t, brokers[0], dlqTopic, dlqFrom), id)
	dh := headerMap(dl.Headers)
	assert.Equal(t, orig.Value, dl.Value)
	assert.Equal(t, eventPrecheckComplete, dh["event-type"])
	assert.Equal(t, "4", dh[kafka.HeaderAttempts])
	assert.Equal(t, "connect: connection refused", dh[kafka.HeaderError])
	assert.Equal(t, groupAIResultHandler, dh[kafka.HeaderGroup])
	status, _ := bountyState(t, pool, id)
	assert.Equal(t, "ai_precheck", status)

	srcFrom := endOffsets(t, brokers[0], topic)
	dlRec := kafka.Record{Topic: dl.Topic, Partition: dl.Partition, Offset: dl.Offset, Key: dl.Key, Value: dl.Value, Headers: dh}
	copied, err := (&kafka.Replayer{Fetcher: &oneRecord{recs: []kafka.Record{dlRec}}, Producer: w, Log: quietLog,
		Idle: 10 * time.Millisecond}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, copied)
	back := mine(t, readSince(t, brokers[0], topic, srcFrom), id)
	bh := headerMap(back.Headers)
	assert.Equal(t, orig.Value, back.Value)
	assert.Equal(t, eventPrecheckComplete, bh["event-type"])
	assert.NotContains(t, bh, kafka.HeaderError)
	assert.NotContains(t, bh, kafka.HeaderAttempts)
	assert.NotEmpty(t, bh[kafka.HeaderReplayedFrom])

	backRec := kafka.Record{Topic: back.Topic, Partition: back.Partition, Offset: back.Offset, Key: back.Key, Value: back.Value, Headers: bh}
	before := traceOf(t, pool, id)
	ok := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: &oneRecord{}, Handle: h.Handle, Log: quietLog, Sleep: noSleep, DLQ: w}
	require.NoError(t, ok.Process(ctx, backRec))
	require.NoError(t, ok.Process(ctx, backRec))
	status, _ = bountyState(t, pool, id)
	assert.Equal(t, "pending_acceptance", status)
	assert.Equal(t, before.events+1, traceOf(t, pool, id).events)
}

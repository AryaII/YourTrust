package kafka

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	kgo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeFetcher struct {
	recs    []Record
	commits []Record
	commitE error
}

func (f *fakeFetcher) Fetch(ctx context.Context) (Record, error) {
	if len(f.recs) == 0 {
		<-ctx.Done()
		return Record{}, ctx.Err()
	}
	r := f.recs[0]
	f.recs = f.recs[1:]
	return r, nil
}
func (f *fakeFetcher) Commit(_ context.Context, r Record) error {
	if f.commitE != nil {
		return f.commitE
	}
	f.commits = append(f.commits, r)
	return nil
}
func (f *fakeFetcher) Close() error { return nil }

type sleeps struct{ got []time.Duration }

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	return ctx.Err()
}

func rec(off int64) Record {
	return Record{Topic: "a3.bounty.events", Partition: 1, Offset: off, Key: []byte("K"), Value: []byte(`{"v":1}`),
		Headers: map[string]string{"event-type": "bounty.submitted", "x-request-id": "r1"}}
}

func newConsumer(f Fetcher, h Handler, s *sleeps, logs io.Writer) *Consumer {
	return &Consumer{Group: "ai-task-dispatcher", Fetcher: f, Handle: h, Sleep: s.sleep,
		Log: slog.New(slog.NewJSONHandler(logs, nil))}
}

func TestNfrMq_ConsumerCommitsOnlyAfterSuccess(t *testing.T) {
	f, s := &fakeFetcher{}, &sleeps{}
	var seen []int64
	c := newConsumer(f, func(_ context.Context, r Record) error { seen = append(seen, r.Offset); return nil }, s, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(7)))
	assert.Equal(t, []int64{7}, seen)
	require.Len(t, f.commits, 1)
	assert.Equal(t, int64(7), f.commits[0].Offset)
	assert.Empty(t, s.got, "no waiting")
}

// Database down for a while: retry after 1 s, 5 s, 30 s, then every 30 s; nothing is committed until the handler
// succeeds, so nothing is lost.
func TestNfrMq_ConsumerRetriesTransientErrorsUntilSuccess(t *testing.T) {
	f, s := &fakeFetcher{}, &sleeps{}
	calls := 0
	c := newConsumer(f, func(context.Context, Record) error {
		calls++
		if calls < 6 {
			assert.Empty(t, f.commits, "no commit before success")
			return errors.New("db down")
		}
		return nil
	}, s, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(9)))
	assert.Equal(t, 6, calls)
	assert.Equal(t, []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}, s.got)
	require.Len(t, f.commits, 1)
	assert.Equal(t, int64(9), f.commits[0].Offset)
}

// A message that can never be applied is logged (position only, never the value) and committed without retry, so
// it does not block its partition (a consumer without DLQ; with one it is dead-lettered, dlq_test.go).
func TestNfrMq_ConsumerPermanentErrorIsLoggedAndSkipped(t *testing.T) {
	f, s := &fakeFetcher{}, &sleeps{}
	var logs bytes.Buffer
	calls := 0
	c := newConsumer(f, func(context.Context, Record) error { calls++; return Permanent(errors.New("not JSON")) }, s, &logs)
	r := rec(3)
	r.Value = []byte(`{"secret-body":"do not log"}`)
	require.NoError(t, c.Process(context.Background(), r))
	assert.Equal(t, 1, calls)
	assert.Empty(t, s.got)
	require.Len(t, f.commits, 1)
	assert.Contains(t, logs.String(), "cannot be applied")
	assert.Contains(t, logs.String(), `"offset":3`)
	assert.NotContains(t, logs.String(), "do not log")
}

// Shutdown in the middle of the retries: nothing committed; the message comes back after the restart.
func TestNfrMq_ConsumerShutdownDuringRetryCommitsNothing(t *testing.T) {
	f := &fakeFetcher{}
	ctx, cancel := context.WithCancel(context.Background())
	c := newConsumer(f, func(context.Context, Record) error { return errors.New("db down") }, &sleeps{}, io.Discard)
	c.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	assert.ErrorIs(t, c.Process(ctx, rec(5)), context.Canceled)
	assert.Empty(t, f.commits)
}

func TestNfrMq_ConsumerShutdownDuringHandlerCommitsNothing(t *testing.T) {
	f := &fakeFetcher{}
	ctx, cancel := context.WithCancel(context.Background())
	c := newConsumer(f, func(context.Context, Record) error { cancel(); return context.Canceled }, &sleeps{}, io.Discard)
	assert.ErrorIs(t, c.Process(ctx, rec(5)), context.Canceled)
	assert.Empty(t, f.commits)
}

// A failed commit is not fatal: the message is redelivered and the idempotent handler skips it.
func TestNfrMq_ConsumerCommitFailureIsLoggedNotFatal(t *testing.T) {
	f := &fakeFetcher{commitE: errors.New("rebalance")}
	var logs bytes.Buffer
	c := newConsumer(f, func(context.Context, Record) error { return nil }, &sleeps{}, &logs)
	require.NoError(t, c.Process(context.Background(), rec(6)))
	assert.Contains(t, logs.String(), "will be redelivered")
}

// Run processes records in fetch order and stops when ctx ends.
func TestNfrMq_ConsumerRunInOrder(t *testing.T) {
	f := &fakeFetcher{recs: []Record{rec(1), rec(2), rec(3)}}
	ctx, cancel := context.WithCancel(context.Background())
	var seen []int64
	c := newConsumer(f, func(_ context.Context, r Record) error {
		seen = append(seen, r.Offset)
		if r.Offset == 2 {
			return Permanent(errors.New("bad payload"))
		}
		if r.Offset == 3 {
			cancel()
		}
		return nil
	}, &sleeps{}, io.Discard)
	assert.ErrorIs(t, c.Run(ctx), context.Canceled)
	assert.Equal(t, []int64{1, 2, 3}, seen)
	assert.Len(t, f.commits, 2, "1 and 2 (skipped); 3 was cancelled before its commit")
}

func TestNfrMq_PerMessageErrors(t *testing.T) {
	assert.Equal(t, []error{nil, nil}, perMessage(nil, 2))
	boom := errors.New("no leader")
	assert.Equal(t, []error{boom, boom, boom}, perMessage(boom, 3))
}

func TestNfrMq_PerMessageKeepsKafkaWriteErrors(t *testing.T) {
	boom := errors.New("not leader for partition")
	assert.Equal(t, []error{nil, boom}, perMessage(kgo.WriteErrors{nil, boom}, 2))
}

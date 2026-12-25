package kafka

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loopback is a producer that behaves like a consumer whose handler fails at once: every replayed message comes back
// on the dead-letter topic behind the ones already there (review finding: without End this never ends).
type loopback struct {
	f    *fakeFetcher
	next int64
	got  int
}

func (l *loopback) Produce(_ context.Context, msgs []Message) []error {
	for _, m := range msgs {
		l.got++
		d := DeadLetter(Record{Topic: m.Topic, Key: []byte(m.Key), Value: m.Value, Headers: m.Headers}, "g", 1, errors.New("bad"))
		l.f.recs = append(l.f.recs, Record{Topic: d.Topic, Offset: l.next, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers})
		l.next++
	}
	return make([]error, len(msgs))
}
func (l *loopback) Close() error { return nil }

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// A message that fails again right after its replay is not copied a second time in the same run: the run copies the
// two messages the topic held at its start and ends, without waiting for the idle time.
func TestNfrMq_ReplayerStopsAtStartEndOffsets(t *testing.T) {
	d := DeadLetter(rec(1), "g", 1, errors.New("bad"))
	f := &fakeFetcher{recs: []Record{
		{Topic: d.Topic, Offset: 0, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers},
		{Topic: d.Topic, Offset: 1, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers},
	}}
	p := &loopback{f: f, next: 2}
	done := make(chan struct{})
	var n int
	var err error
	go func() {
		n, err = (&Replayer{Fetcher: f, Producer: p, Log: discard, Idle: time.Hour, End: map[int]int64{0: 2}}).Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("replay did not end")
	}
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Equal(t, 2, p.got)
	require.Len(t, f.commits, 2)
	assert.Equal(t, int64(1), f.commits[1].Offset)
}

// A record at or after End (written after the start) is neither copied nor committed.
func TestNfrMq_ReplayerSkipsRecordsAfterEnd(t *testing.T) {
	d := DeadLetter(rec(1), "g", 1, errors.New("bad"))
	f := &fakeFetcher{recs: []Record{
		{Topic: d.Topic, Partition: 0, Offset: 5, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers},
		{Topic: d.Topic, Partition: 1, Offset: 0, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers},
	}}
	p := &dlqSink{}
	n, err := (&Replayer{Fetcher: f, Producer: p, Log: discard, Idle: 10 * time.Millisecond, End: map[int]int64{0: 5, 1: 1}}).Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, f.commits, 1)
	assert.Equal(t, 1, f.commits[0].Partition)
}

// An empty dead-letter topic (end offset 0 everywhere) ends at once.
func TestNfrMq_ReplayerEmptyTopicEndsAtOnce(t *testing.T) {
	n, err := (&Replayer{Fetcher: &fakeFetcher{}, Producer: &dlqSink{}, Log: discard, Idle: time.Hour,
		End: map[int]int64{0: 0, 1: 0}}).Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

// cancelOnProduce acknowledges the dead letter while shutdown begins.
type cancelOnProduce struct {
	cancel context.CancelFunc
	got    int
}

func (c *cancelOnProduce) Produce(_ context.Context, msgs []Message) []error {
	c.got += len(msgs)
	c.cancel()
	return make([]error, len(msgs))
}
func (c *cancelOnProduce) Close() error { return nil }

// ctxFetcher's Commit honours ctx, like kafka-go's.
type ctxFetcher struct{ fakeFetcher }

func (f *ctxFetcher) Commit(ctx context.Context, r Record) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.fakeFetcher.Commit(ctx, r)
}

// Shutdown while the dead letter is acknowledged: the offset is still stored, so the restart does not dead-letter
// the same message a second time.
func TestNfrMq_DLQAcknowledgedDuringShutdownStillCommits(t *testing.T) {
	f := &ctxFetcher{}
	ctx, cancel := context.WithCancel(context.Background())
	p := &cancelOnProduce{cancel: cancel}
	c := dlqConsumer(f, func(context.Context, Record) error { return Permanent(errors.New("bad")) }, &sleeps{}, p, io.Discard)
	assert.ErrorIs(t, c.Process(ctx, rec(16)), context.Canceled)
	assert.Equal(t, 1, p.got)
	require.Len(t, f.commits, 1)
}

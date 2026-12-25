package kafka

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dlqSink records what it was asked to produce; fail holds the errors of the next calls (nil = acknowledged).
type dlqSink struct {
	got  []Message
	fail []error
}

func (p *dlqSink) Produce(_ context.Context, msgs []Message) []error {
	errs := make([]error, len(msgs))
	if len(p.fail) > 0 {
		err := p.fail[0]
		p.fail = p.fail[1:]
		if err != nil {
			for i := range errs {
				errs[i] = err
			}
			return errs
		}
	}
	p.got = append(p.got, msgs...)
	return errs
}
func (p *dlqSink) Close() error { return nil }

func dlqConsumer(f Fetcher, h Handler, s *sleeps, dlq Producer, logs io.Writer) *Consumer {
	c := newConsumer(f, h, s, logs)
	c.DLQ = dlq
	return c
}

// A transient error that outlives the three retries (1 s, 5 s, 30 s) goes to <topic>.dlq after the 4th run, with
// the same key, value and headers plus x-error and x-attempts; the offset is committed only after that.
func TestNfrMq_DLQTransientErrorAfterThreeRetries(t *testing.T) {
	f, s, p := &fakeFetcher{}, &sleeps{}, &dlqSink{}
	var logs bytes.Buffer
	calls := 0
	c := dlqConsumer(f, func(context.Context, Record) error {
		calls++
		assert.Empty(t, p.got, "not dead-lettered before the last retry")
		return errors.New("db down")
	}, s, p, &logs)
	r := rec(11)
	r.Value = []byte(`{"secret-body":"do not log"}`)
	require.NoError(t, c.Process(context.Background(), r))

	assert.Equal(t, 4, calls, "first run + 3 retries")
	assert.Equal(t, []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}, s.got)
	require.Len(t, p.got, 1)
	m := p.got[0]
	assert.Equal(t, "a3.bounty.events.dlq", m.Topic)
	assert.Equal(t, "K", m.Key)
	assert.Equal(t, r.Value, m.Value)
	assert.Equal(t, "bounty.submitted", m.Headers["event-type"])
	assert.Equal(t, "r1", m.Headers["x-request-id"])
	assert.Equal(t, "db down", m.Headers[HeaderError])
	assert.Equal(t, "4", m.Headers[HeaderAttempts])
	assert.Equal(t, "ai-task-dispatcher", m.Headers[HeaderGroup])
	assert.Equal(t, "a3.bounty.events", m.Headers[HeaderOriginalTopic])
	assert.Equal(t, "1", m.Headers[HeaderOriginalPartition])
	assert.Equal(t, "11", m.Headers[HeaderOriginalOffset])
	require.Len(t, f.commits, 1)
	assert.Equal(t, int64(11), f.commits[0].Offset)
	assert.Contains(t, logs.String(), "dead-lettered")
	assert.NotContains(t, logs.String(), "do not log", "the value is never logged")
	assert.NotContains(t, r.Headers, HeaderError, "the record's own headers are not changed")
}

// The handler succeeding on the last retry means no dead letter.
func TestNfrMq_DLQNotUsedWhenLastRetrySucceeds(t *testing.T) {
	f, s, p := &fakeFetcher{}, &sleeps{}, &dlqSink{}
	calls := 0
	c := dlqConsumer(f, func(context.Context, Record) error {
		calls++
		if calls < 4 {
			return errors.New("db down")
		}
		return nil
	}, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(12)))
	assert.Equal(t, 4, calls)
	assert.Empty(t, p.got)
	require.Len(t, f.commits, 1)
}

// A Permanent error goes to the dead-letter topic at once, without retrying.
func TestNfrMq_DLQPermanentErrorAtOnce(t *testing.T) {
	f, s, p := &fakeFetcher{}, &sleeps{}, &dlqSink{}
	calls := 0
	c := dlqConsumer(f, func(context.Context, Record) error { calls++; return Permanent(errors.New("not JSON")) }, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(13)))
	assert.Equal(t, 1, calls)
	assert.Empty(t, s.got)
	require.Len(t, p.got, 1)
	assert.Equal(t, "1", p.got[0].Headers[HeaderAttempts])
	assert.Equal(t, "not JSON", p.got[0].Headers[HeaderError])
	require.Len(t, f.commits, 1)
}

// Kafka refuses the dead letter: no commit until it is acknowledged (nothing lost), retried every 30 s.
func TestNfrMq_DLQPublishFailureCommitsNothingUntilAcknowledged(t *testing.T) {
	f, s := &fakeFetcher{}, &sleeps{}
	down := errors.New("leader not available")
	p := &dlqSink{fail: []error{down, down}}
	c := dlqConsumer(f, func(context.Context, Record) error {
		assert.Empty(t, f.commits)
		return Permanent(errors.New("bad"))
	}, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(14)))
	assert.Equal(t, []time.Duration{30 * time.Second, 30 * time.Second}, s.got)
	require.Len(t, p.got, 1)
	require.Len(t, f.commits, 1)
}

// Shutdown while the dead-letter publish is failing: nothing committed, the message comes back after the restart.
func TestNfrMq_DLQShutdownDuringPublishRetryCommitsNothing(t *testing.T) {
	f := &fakeFetcher{}
	ctx, cancel := context.WithCancel(context.Background())
	p := &dlqSink{fail: []error{errors.New("down"), errors.New("down")}}
	c := dlqConsumer(f, func(context.Context, Record) error { return Permanent(errors.New("bad")) }, &sleeps{}, p, io.Discard)
	c.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	assert.ErrorIs(t, c.Process(ctx, rec(15)), context.Canceled)
	assert.Empty(t, f.commits)
	assert.Empty(t, p.got)
}

// x-error is capped and stays valid UTF-8.
func TestNfrMq_DLQErrorHeaderCapped(t *testing.T) {
	m := DeadLetter(rec(1), "g", 1, errors.New(strings.Repeat("错", 400)))
	assert.LessOrEqual(t, len(m.Headers[HeaderError]), maxErrorHeader)
	assert.True(t, strings.HasPrefix(m.Headers[HeaderError], "错"))
	assert.NotContains(t, m.Headers[HeaderError], "\uFFFD")
}

// Replay puts the message back on its source topic with its key, value and original headers, without the
// dead-letter headers, plus x-replayed-from; dead-lettering it again records fresh values.
func TestNfrMq_ReplayMessageRestoresOriginal(t *testing.T) {
	orig := rec(21)
	dl := DeadLetter(orig, "ai-task-dispatcher", 4, errors.New("db down"))
	back, err := ReplayMessage(Record{Topic: dl.Topic, Partition: 2, Offset: 7, Key: []byte(dl.Key), Value: dl.Value, Headers: dl.Headers})
	require.NoError(t, err)
	assert.Equal(t, orig.Topic, back.Topic)
	assert.Equal(t, "K", back.Key)
	assert.Equal(t, orig.Value, back.Value)
	want := map[string]string{"event-type": "bounty.submitted", "x-request-id": "r1",
		HeaderReplayedFrom: "a3.bounty.events.dlq/2/7"}
	assert.Equal(t, want, back.Headers)

	again := DeadLetter(Record{Topic: back.Topic, Key: []byte(back.Key), Value: back.Value, Headers: back.Headers}, "g", 1, errors.New("x"))
	assert.Equal(t, "1", again.Headers[HeaderAttempts])
	_, err = ReplayMessage(Record{Topic: "a3.bounty.events"})
	assert.Error(t, err, "not a dead-letter topic")
}

// The replayer copies every message, commits each one only after the source topic acknowledged it, and stops when
// the dead-letter topic is idle.
func TestNfrMq_ReplayerCopiesAndCommitsEach(t *testing.T) {
	d1 := DeadLetter(rec(1), "g", 4, errors.New("e"))
	d2 := DeadLetter(rec(2), "g", 1, errors.New("e"))
	f := &fakeFetcher{recs: []Record{
		{Topic: d1.Topic, Offset: 0, Key: []byte(d1.Key), Value: d1.Value, Headers: d1.Headers},
		{Topic: d2.Topic, Offset: 1, Key: []byte(d2.Key), Value: d2.Value, Headers: d2.Headers},
	}}
	p := &dlqSink{}
	n, err := (&Replayer{Fetcher: f, Producer: p, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Idle: 10 * time.Millisecond}).Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	require.Len(t, p.got, 2)
	assert.Equal(t, "a3.bounty.events", p.got[0].Topic)
	assert.Len(t, f.commits, 2)
}

// The source topic refuses the copy: the replayer stops without committing that message, so the next run copies it.
func TestNfrMq_ReplayerProduceFailureCommitsNothing(t *testing.T) {
	d := DeadLetter(rec(1), "g", 4, errors.New("e"))
	f := &fakeFetcher{recs: []Record{{Topic: d.Topic, Key: []byte(d.Key), Value: d.Value, Headers: d.Headers}}}
	p := &dlqSink{fail: []error{errors.New("down")}}
	n, err := (&Replayer{Fetcher: f, Producer: p, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Idle: 10 * time.Millisecond}).Run(context.Background())
	require.Error(t, err)
	assert.Equal(t, 0, n)
	assert.Empty(t, f.commits)
}

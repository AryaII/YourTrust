package kafka

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// yt_kafka_dead_letters_total{group,topic} (docs/deferred.md row 24): one per message the dead-letter topic
// acknowledged. The registry is shared by the test binary, so every test uses its own group and compares before and
// after (passes with -count=2).
func deadLettersOf(group, topic string) float64 {
	return metrics.Value("yt_kafka_dead_letters_total", map[string]string{"group": group, "topic": topic})
}

// A counted error after the three retries: one dead letter, labelled with the consumer group and the source topic,
// and the ERROR line per dead letter is still written.
func TestNfrMq_DeadLetterMetricCountsTransientAfterRetries(t *testing.T) {
	const group = "dlq-metric-transient"
	before := deadLettersOf(group, "a3.bounty.events")
	p := &dlqSink{}
	var logs bytes.Buffer
	c := dlqConsumer(&fakeFetcher{}, func(context.Context, Record) error { return errors.New("db down") },
		&sleeps{}, p, &logs)
	c.Group = group
	require.NoError(t, c.Process(context.Background(), rec(21)))
	require.Len(t, p.got, 1)
	assert.Equal(t, 1.0, deadLettersOf(group, "a3.bounty.events")-before)
	assert.Equal(t, 0.0, deadLettersOf(group, "a3.bounty.events.dlq"), "labelled with the source topic, not the .dlq one")
	assert.Contains(t, logs.String(), `"level":"ERROR"`)
	assert.Contains(t, logs.String(), "kafka message dead-lettered")
}

// A Permanent error is dead-lettered at once and counted once.
func TestNfrMq_DeadLetterMetricCountsPermanent(t *testing.T) {
	const group = "dlq-metric-permanent"
	before := deadLettersOf(group, "a3.bounty.events")
	c := dlqConsumer(&fakeFetcher{}, func(context.Context, Record) error { return Permanent(errors.New("not JSON")) },
		&sleeps{}, &dlqSink{}, io.Discard)
	c.Group = group
	require.NoError(t, c.Process(context.Background(), rec(22)))
	require.NoError(t, c.Process(context.Background(), rec(23)))
	assert.Equal(t, 2.0, deadLettersOf(group, "a3.bounty.events")-before)
}

// The dead-letter topic refuses twice, then acknowledges: one message, counted once (not per publish attempt).
func TestNfrMq_DeadLetterMetricCountsOnlyAcknowledgedPublish(t *testing.T) {
	const group = "dlq-metric-publish-retry"
	before := deadLettersOf(group, "a3.bounty.events")
	down := errors.New("leader not available")
	s := &sleeps{}
	c := dlqConsumer(&fakeFetcher{}, func(context.Context, Record) error { return Permanent(errors.New("bad")) },
		s, &dlqSink{fail: []error{down, down}}, io.Discard)
	c.Group = group
	require.NoError(t, c.Process(context.Background(), rec(24)))
	assert.Equal(t, []time.Duration{30 * time.Second, 30 * time.Second}, s.got)
	assert.Equal(t, 1.0, deadLettersOf(group, "a3.bounty.events")-before)
}

// Shutdown while the publish keeps failing: nothing reached the dead-letter topic, nothing is counted.
func TestNfrMq_DeadLetterMetricNotCountedWhenNeverAcknowledged(t *testing.T) {
	const group = "dlq-metric-shutdown"
	before := deadLettersOf(group, "a3.bounty.events")
	ctx, cancel := context.WithCancel(context.Background())
	c := dlqConsumer(&fakeFetcher{}, func(context.Context, Record) error { return Permanent(errors.New("bad")) },
		&sleeps{}, &dlqSink{fail: []error{errors.New("down"), errors.New("down")}}, io.Discard)
	c.Group = group
	c.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	assert.ErrorIs(t, c.Process(ctx, rec(25)), context.Canceled)
	assert.Equal(t, 0.0, deadLettersOf(group, "a3.bounty.events")-before)
}

// No dead letter, no count: the last retry succeeds, or the consumer has no DLQ (a Permanent error is logged and
// skipped, the behaviour before M5).
func TestNfrMq_DeadLetterMetricNotCountedWithoutDeadLetter(t *testing.T) {
	const group = "dlq-metric-none"
	before := deadLettersOf(group, "a3.bounty.events")
	calls := 0
	c := dlqConsumer(&fakeFetcher{}, func(context.Context, Record) error {
		calls++
		if calls < 4 {
			return errors.New("db down")
		}
		return nil
	}, &sleeps{}, &dlqSink{}, io.Discard)
	c.Group = group
	require.NoError(t, c.Process(context.Background(), rec(26)))

	noDLQ := newConsumer(&fakeFetcher{}, func(context.Context, Record) error { return Permanent(errors.New("bad")) },
		&sleeps{}, io.Discard)
	noDLQ.Group = group
	require.NoError(t, noDLQ.Process(context.Background(), rec(27)))
	assert.Equal(t, 0.0, deadLettersOf(group, "a3.bounty.events")-before)
}

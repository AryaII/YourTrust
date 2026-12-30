package kafka

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

func lagOf(group, topic string) float64 {
	return metrics.Value("kafka_consumer_lag", map[string]string{"group": group, "topic": topic})
}

// CI-O-010: kafka_consumer_lag{group,topic} is the sum over partitions of the messages not yet committed. While a
// message is being handled it still counts; after its commit it does not.
func TestMetrics_ConsumerLagFromHighWaterMark(t *testing.T) {
	const group, topic = "lag-test-group", "lag-test.topic"
	f, s := &fakeFetcher{}, &sleeps{}
	var during []float64
	c := newConsumer(f, func(context.Context, Record) error {
		during = append(during, lagOf(group, topic))
		return nil
	}, s, io.Discard)
	c.Group = group

	// partition 0: offset 4 of end 10 → 6 waiting incl. this one, 5 after the commit
	require.NoError(t, c.Process(context.Background(), Record{Topic: topic, Partition: 0, Offset: 4, HighWaterMark: 10}))
	require.Equal(t, []float64{6}, during)
	require.Equal(t, 5.0, lagOf(group, topic))

	// partition 1: the last message (offset 2 of end 3) → summed with partition 0: 5 + 1 during, 5 + 0 after
	require.NoError(t, c.Process(context.Background(), Record{Topic: topic, Partition: 1, Offset: 2, HighWaterMark: 3}))
	require.Equal(t, []float64{6, 6}, during)
	require.Equal(t, 5.0, lagOf(group, topic))

	// partition 0 caught up
	require.NoError(t, c.Process(context.Background(), Record{Topic: topic, Partition: 0, Offset: 9, HighWaterMark: 10}))
	require.Equal(t, 0.0, lagOf(group, topic))
}

// A caller that builds a new Consumer per batch (as the telemetry writer's slow path does) still sums every partition
// of its group and topic: the lag table is per process, not per Consumer.
func TestMetrics_ConsumerLagSurvivesNewConsumerPerBatch(t *testing.T) {
	const group, topic = "lag-test-group-3", "lag-test.topic"
	for _, r := range []Record{
		{Topic: topic, Partition: 0, Offset: 0, HighWaterMark: 4}, // 3 left after commit
		{Topic: topic, Partition: 1, Offset: 0, HighWaterMark: 3}, // 2 left after commit
	} {
		c := newConsumer(&fakeFetcher{}, func(context.Context, Record) error { return nil }, &sleeps{}, io.Discard)
		c.Group = group
		require.NoError(t, c.Process(context.Background(), r))
	}
	require.Equal(t, 5.0, lagOf(group, topic))
}

// A failed commit leaves the lag as it was at fetch time (the message will be delivered again); a Record without a
// high watermark (a fake or a tool) changes nothing.
func TestMetrics_ConsumerLagUnchangedOnFailedCommitOrUnknownMark(t *testing.T) {
	const group, topic = "lag-test-group-2", "lag-test.topic"
	f, s := &fakeFetcher{commitE: context.DeadlineExceeded}, &sleeps{}
	c := newConsumer(f, func(context.Context, Record) error { return nil }, s, io.Discard)
	c.Group = group
	require.NoError(t, c.Process(context.Background(), Record{Topic: topic, Offset: 1, HighWaterMark: 5}))
	require.Equal(t, 4.0, lagOf(group, topic))
	f.commitE = nil
	require.NoError(t, c.Process(context.Background(), Record{Topic: topic, Offset: 2}))
	require.Equal(t, 4.0, lagOf(group, topic))
}

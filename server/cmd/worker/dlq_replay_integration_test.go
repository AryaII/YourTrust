//go:build integration

package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// TestNfrMq_DLQReplayCommandRealKafka_Integration: what `make dlq-replay TOPIC=notify.events.dlq` runs (replayDLQ:
// end offsets, the group reader <ns>.dlq-replay.notify.events, the writer), on the namespace's broker. Two dead
// letters go back to <ns>.notify.events with their key, value and original headers; the group's offsets are
// committed, so a second run copies nothing. notify.events has no consumer yet, so nothing else reads the copies.
func TestNfrMq_DLQReplayCommandRealKafka_Integration(t *testing.T) {
	brokers := kafka.Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n := ns.NS(os.Getenv("YT_NS"))
	const src = "notify.events"
	topic := n.Topic(src)
	w := kafka.NewWriter(brokers)
	t.Cleanup(func() { _ = w.Close() })

	keys := []string{ids.NewULID(), ids.NewULID()}
	var dead []kafka.Message
	for i, k := range keys {
		orig := kafka.Record{Topic: topic, Partition: 0, Offset: int64(i), Key: []byte(k), Value: []byte(`{"event_id":"x"}`),
			Headers: map[string]string{"event-type": "notification.created", "x-request-id": "req-" + k}}
		dead = append(dead, kafka.DeadLetter(orig, "notifier", 4, errors.New("db down")))
	}
	for _, err := range w.Produce(ctx, dead) {
		require.NoError(t, err)
	}

	srcFrom := endOffsets(t, brokers[0], topic)
	copied, err := replayDLQ(ctx, brokers, n, src, 20*time.Second, quietLog)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, copied, 2, "ours, plus any earlier dead letters of this namespace's group")
	back := readSince(t, brokers[0], topic, srcFrom)
	for _, k := range keys {
		m := mine(t, back, k)
		h := headerMap(m.Headers)
		assert.Equal(t, `{"event_id":"x"}`, string(m.Value))
		assert.Equal(t, "notification.created", h["event-type"])
		assert.Equal(t, "req-"+k, h["x-request-id"])
		assert.NotContains(t, h, kafka.HeaderError)
		assert.NotContains(t, h, kafka.HeaderAttempts)
		assert.Contains(t, h[kafka.HeaderReplayedFrom], topic+kafka.DLQSuffix+"/")
	}

	again, err := replayDLQ(ctx, brokers, n, src, 20*time.Second, quietLog)
	require.NoError(t, err)
	assert.Equal(t, 0, again, "offsets of the replay group were committed")
}

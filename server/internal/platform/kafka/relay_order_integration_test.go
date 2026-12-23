//go:build integration

package kafka

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// CI-D-002 (7), migration 0004: the relay orders by seq, not by created_at.
//
// Transaction "late" begins first and fixes now() (its created_at), then waits, as if blocked on the business row
// lock. Transaction "early" writes the first change of the same aggregate and commits. Only then does "late" write
// the second change. So the second change has the EARLIER created_at but the LATER seq, and both rows are pending
// together. Ordered by created_at (before 0004) the second change was sent first; ordered by seq it is sent second.
func TestNfrMq_RelayOrdersOneAggregateBySeqNotTxStart_Integration(t *testing.T) {
	pool := testenv.PG(t)
	serializeRelayTests(t, pool)
	ctx := context.Background()
	agg := ids.NewULID()
	w := outbox.Writer{Producer: outbox.ProducerServer, Clock: clock.Real{}}
	ev := func(n int) outbox.Event {
		return outbox.Event{Topic: outbox.TopicBounty, EventType: "test.relayed", AggregateType: "bounty",
			AggregateID: agg, PartitionKey: agg, Payload: testEvent{N: n}}
	}

	late, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = late.Rollback(ctx) }()
	var lateStart time.Time
	require.NoError(t, late.QueryRow(ctx, `SELECT now()`).Scan(&lateStart))
	time.Sleep(20 * time.Millisecond) // created_at of the two rows differs by at least this much

	early, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = early.Rollback(ctx) }()
	firstID, err := w.Write(ctx, early, ev(1))
	require.NoError(t, err)
	require.NoError(t, early.Commit(ctx))

	secondID, err := w.Write(ctx, late, ev(2))
	require.NoError(t, err)
	require.NoError(t, late.Commit(ctx))

	// The scenario really is the one the old order got wrong.
	var firstAt, secondAt time.Time
	var firstSeq, secondSeq int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT created_at, seq FROM outbox_events WHERE id = $1`, firstID).
		Scan(&firstAt, &firstSeq))
	require.NoError(t, pool.QueryRow(ctx, `SELECT created_at, seq FROM outbox_events WHERE id = $1`, secondID).
		Scan(&secondAt, &secondSeq))
	require.True(t, secondAt.Before(firstAt), "second change has the earlier created_at")
	require.Less(t, firstSeq, secondSeq, "second change has the later seq")

	p := &fakeProducer{}
	drain(t, newRelay(pool, p), pool, []uuid.UUID{firstID, secondID})
	got := mine(p, []string{agg})
	require.Len(t, got, 2)
	assert.Equal(t, firstID, got[0].EventID, "first change is sent first")
	assert.Equal(t, secondID, got[1].EventID)
}

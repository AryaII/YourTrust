package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func runQuery(ctx context.Context) {
	tr := Tracer{}
	tr.TraceQueryEnd(tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{}), nil, pgx.TraceQueryEndData{})
}

// CI-O-007: without a Stats in the context the tracer records nothing and hands the same context back.
func TestTracer_NoStatsIsNoop(t *testing.T) {
	ctx := context.Background()
	tr := Tracer{}
	require.Equal(t, ctx, tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{}))
	require.Equal(t, ctx, tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{}))
	require.Equal(t, ctx, tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{}))
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{}) // an end without a start does not panic
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
	tr.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})
	require.Nil(t, StatsFrom(ctx))
}

// A batch of three counts three, its time once; a COPY counts one.
func TestTracer_BatchAndCopy(t *testing.T) {
	ctx, st := WithStats(context.Background())
	tr := Tracer{}
	b := &pgx.Batch{}
	for i := 0; i < 3; i++ {
		b.Queue("SELECT 1")
	}
	bctx := tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: b})
	tr.TraceBatchQuery(bctx, nil, pgx.TraceBatchQueryData{}) // only the first ran: the count stays 3
	time.Sleep(2 * time.Millisecond)
	tr.TraceBatchEnd(bctx, nil, pgx.TraceBatchEndData{})
	require.Equal(t, int64(3), st.Queries())
	require.GreaterOrEqual(t, st.Duration(), 2*time.Millisecond)
	tr.TraceCopyFromEnd(tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{}), nil, pgx.TraceCopyFromEndData{})
	require.Equal(t, int64(4), st.Queries())
}

// pgx may call an end hook twice for one start (a batch that fails while being prepared): it counts once.
func TestTracer_DoubleEndCountsOnce(t *testing.T) {
	ctx, st := WithStats(context.Background())
	tr := Tracer{}
	b := &pgx.Batch{}
	b.Queue("SELECT 1")
	b.Queue("SELECT 2")
	bctx := tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: b})
	tr.TraceBatchEnd(bctx, nil, pgx.TraceBatchEndData{})
	tr.TraceBatchEnd(bctx, nil, pgx.TraceBatchEndData{})
	require.Equal(t, int64(2), st.Queries())
}

// Concurrent statements of one request are all counted (atomic counter).
func TestStats_Concurrent(t *testing.T) {
	ctx, st := WithStats(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); runQuery(ctx) }()
	}
	wg.Wait()
	require.Equal(t, int64(50), st.Queries())
}

// A Stats opened inside another counts into both; the outer one is not reset by it.
func TestStats_Nested(t *testing.T) {
	outer, so := WithStats(context.Background())
	runQuery(outer)
	inner, si := WithStats(outer)
	runQuery(inner)
	runQuery(inner)
	require.Equal(t, int64(2), si.Queries())
	require.Equal(t, int64(3), so.Queries())
}

func BenchmarkTracer(b *testing.B) {
	b.Run("no stats (outside a request)", func(b *testing.B) {
		ctx := context.Background()
		for i := 0; i < b.N; i++ {
			runQuery(ctx)
		}
	})
	b.Run("with stats (in a request)", func(b *testing.B) {
		ctx, _ := WithStats(context.Background())
		for i := 0; i < b.N; i++ {
			runQuery(ctx)
		}
	})
}

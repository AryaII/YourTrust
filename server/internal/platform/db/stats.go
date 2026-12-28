package db

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stats counts the statements one unit of work (one HTTP request, or the block a test measures) sent to PostgreSQL
// and the time it waited for them (CI-O-007, docs/conventions.md §8). It travels in a context (WithStats); Tracer adds
// to the Stats of the context a statement runs with. Safe for concurrent use. What counts is in README.md: keep it
// stable, other modules' tests compare these numbers.
type Stats struct {
	queries atomic.Int64
	nanos   atomic.Int64
	parent  *Stats // a Stats opened inside another one counts into both (a test around a whole request)
}

// Queries is the number of statements counted so far.
func (s *Stats) Queries() int64 { return s.queries.Load() }

// Duration is the summed time waited for them.
func (s *Stats) Duration() time.Duration { return time.Duration(s.nanos.Load()) }

func (s *Stats) add(n int64, d time.Duration) {
	for x := s; x != nil; x = x.parent {
		x.queries.Add(n)
		x.nanos.Add(int64(d))
	}
}

type statsKey struct{}

// WithStats returns a context that carries a new Stats, and that Stats. A Stats already in ctx keeps counting: it
// receives every statement the new one receives.
func WithStats(ctx context.Context) (context.Context, *Stats) {
	s := &Stats{parent: StatsFrom(ctx)}
	return context.WithValue(ctx, statsKey{}, s), s
}

// StatsFrom returns the Stats of ctx, or nil.
func StatsFrom(ctx context.Context) *Stats {
	s, _ := ctx.Value(statsKey{}).(*Stats)
	return s
}

// Tracer is the pgx tracer Open and testenv install on every pool. It counts only when the statement's context
// carries a Stats; otherwise (worker jobs, consumers, anything outside a request) it returns at once and records
// nothing. It never reads or keeps the SQL text or the arguments.
type Tracer struct{}

var (
	_ pgx.QueryTracer    = Tracer{}
	_ pgx.BatchTracer    = Tracer{}
	_ pgx.CopyFromTracer = Tracer{}
)

type startKey struct{}

type started struct {
	stats *Stats
	at    time.Time
	n     int64       // statements this call counts, fixed at its start
	done  atomic.Bool // pgx may call the end hook twice (a batch that fails while being prepared): count once
}

func begin(ctx context.Context, n int64) context.Context {
	s := StatsFrom(ctx)
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, startKey{}, &started{stats: s, at: time.Now(), n: n})
}

func end(ctx context.Context) {
	if st, ok := ctx.Value(startKey{}).(*started); ok && st.done.CompareAndSwap(false, true) {
		st.stats.add(st.n, time.Since(st.at))
	}
}

// TraceQueryStart is called by Exec, Query and QueryRow (and by pgx for BEGIN, COMMIT and ROLLBACK, which it sends
// with Exec).
func (Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return begin(ctx, 1)
}

// TraceQueryEnd counts one statement. For Query it runs when the rows are closed.
func (Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) { end(ctx) }

// TraceBatchStart opens the batch: it counts every statement queued in it, whether or not each one runs (a batch
// stops at its first failing statement, and pgx may fail it before any runs), so the count does not depend on where
// a batch fails.
func (Tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var n int64
	if data.Batch != nil {
		n = int64(data.Batch.Len())
	}
	return begin(ctx, n)
}

// TraceBatchQuery adds nothing: the batch was counted at its start.
func (Tracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd adds the batch's statements and its time once.
func (Tracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) { end(ctx) }

// TraceCopyFromStart opens a COPY.
func (Tracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return begin(ctx, 1)
}

// TraceCopyFromEnd counts the COPY as one statement.
func (Tracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	end(ctx)
}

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
}

func begin(ctx context.Context) context.Context {
	s := StatsFrom(ctx)
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, startKey{}, started{stats: s, at: time.Now()})
}

func end(ctx context.Context, n int64) {
	if st, ok := ctx.Value(startKey{}).(started); ok {
		st.stats.add(n, time.Since(st.at))
	}
}

// TraceQueryStart is called by Exec, Query and QueryRow (and by pgx for BEGIN, COMMIT and ROLLBACK, which it sends
// with Exec).
func (Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return begin(ctx)
}

// TraceQueryEnd counts one statement. For Query it runs when the rows are closed.
func (Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) { end(ctx, 1) }

// TraceBatchStart opens the batch's time.
func (Tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return begin(ctx)
}

// TraceBatchQuery counts each statement of the batch, with no time of its own.
func (Tracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchQueryData) {
	if st, ok := ctx.Value(startKey{}).(started); ok {
		st.stats.add(1, 0)
	}
}

// TraceBatchEnd adds the batch's time once.
func (Tracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) { end(ctx, 0) }

// TraceCopyFromStart opens a COPY.
func (Tracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return begin(ctx)
}

// TraceCopyFromEnd counts the COPY as one statement.
func (Tracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	end(ctx, 1)
}

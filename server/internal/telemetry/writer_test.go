package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// memFetcher serves recs in order, then blocks until ctx ends; Commit records what was committed.
type memFetcher struct {
	mu        sync.Mutex
	recs      []kafka.Record
	committed []kafka.Record
}

func (f *memFetcher) Fetch(ctx context.Context) (kafka.Record, error) {
	f.mu.Lock()
	if len(f.recs) > 0 {
		r := f.recs[0]
		f.recs = f.recs[1:]
		f.mu.Unlock()
		return r, nil
	}
	f.mu.Unlock()
	<-ctx.Done()
	return kafka.Record{}, ctx.Err()
}

func (f *memFetcher) Commit(_ context.Context, r kafka.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.committed = append(f.committed, r)
	return nil
}

func (f *memFetcher) Close() error { return nil }

// fakeDB answers InsertEvents: fail decides per call (by the rows it gets) whether it errors.
type fakeDB struct {
	mu    sync.Mutex
	calls [][]map[string]any
	fail  func(rows []map[string]any) error
}

func (d *fakeDB) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	var rows []map[string]any
	if err := json.Unmarshal(args[0].([]byte), &rows); err != nil {
		return pgconn.CommandTag{}, err
	}
	d.mu.Lock()
	d.calls = append(d.calls, rows)
	d.mu.Unlock()
	if d.fail != nil {
		if err := d.fail(rows); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return pgconn.NewCommandTag("INSERT 0 " + itoa(len(rows))), nil
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (d *fakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) { panic("not used") }
func (d *fakeDB) QueryRow(context.Context, string, ...any) pgx.Row        { panic("not used") }

// dlq records dead letters.
type dlq struct {
	mu   sync.Mutex
	msgs []kafka.Message
}

func (q *dlq) Produce(_ context.Context, msgs []kafka.Message) []error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.msgs = append(q.msgs, msgs...)
	return make([]error, len(msgs))
}
func (q *dlq) Close() error { return nil }

func rec(t *testing.T, partition int, offset int64, ev any) kafka.Record {
	t.Helper()
	b, err := json.Marshal(ev)
	require.NoError(t, err)
	return kafka.Record{Topic: "telemetry.events", Partition: partition, Offset: offset, Value: b}
}

func noSleep(context.Context, time.Duration) error { return nil }

func newWriter(db *fakeDB, f *memFetcher, q *dlq, logs *bytes.Buffer) *Writer {
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	return &Writer{DB: db, Fetcher: f, DLQ: q, Log: slog.New(slog.NewJSONHandler(logs, nil)), Sleep: noSleep,
		Linger: 20 * time.Millisecond}
}

// One batch = one insert of the valid events; invalid messages are dropped (logged without their value); the last
// offset of each partition is committed once the insert succeeded.
func TestNfrEvt_WriterBatchInsertsAndCommitsPerPartition(t *testing.T) {
	db := &fakeDB{}
	bad := panelOpened(uuidN(9))
	bad["props"] = map[string]any{"domain_hash": "secret-value"}
	recs := []kafka.Record{rec(t, 0, 10, panelOpened(uuidN(1))), rec(t, 1, 5, panelOpened(uuidN(2))),
		rec(t, 0, 11, bad), {Topic: "telemetry.events", Partition: 1, Offset: 6, Value: []byte("not json")},
		rec(t, 0, 12, panelOpened(uuidN(3)))}
	f := &memFetcher{}
	var logs bytes.Buffer
	w := newWriter(db, f, &dlq{}, &logs)
	res, err := w.WriteBatch(context.Background(), recs)
	require.NoError(t, err)
	require.Equal(t, BatchResult{Inserted: 3, Dropped: 2}, res)
	require.Len(t, db.calls, 1)
	require.Len(t, db.calls[0], 3)
	require.Equal(t, []int64{12, 6}, offsets(f.committed))
	require.Equal(t, []int{0, 1}, partitions(f.committed))
	require.NotContains(t, logs.String(), "secret-value")
	require.Contains(t, logs.String(), "telemetry message dropped")
}

func offsets(rs []kafka.Record) []int64 {
	out := make([]int64, len(rs))
	for i, r := range rs {
		out[i] = r.Offset
	}
	return out
}

func partitions(rs []kafka.Record) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.Partition
	}
	return out
}

// A row PostgreSQL refuses (data exception, SQLSTATE 22xxx) fails the batch; the writer then goes one by one: the
// 2 good events are written, the bad one goes to telemetry.events.dlq at once (no retries), every offset is
// committed in order.
func TestNfrEvt_WriterPoisonGoesToDLQAndTheRestIsWritten(t *testing.T) {
	poison := panelOpened(uuidN(2))
	poison["event_time"] = "0000-01-01T00:00:00Z" // RFC 3339 allows year 0; PostgreSQL does not
	db := &fakeDB{fail: func(rows []map[string]any) error {
		for _, r := range rows {
			if r["event_time"] == "0000-01-01T00:00:00Z" {
				return &pgconn.PgError{Code: "22008", Message: "date/time field value out of range"}
			}
		}
		return nil
	}}
	f := &memFetcher{}
	q := &dlq{}
	w := newWriter(db, f, q, nil)
	recs := []kafka.Record{rec(t, 0, 1, panelOpened(uuidN(1))), rec(t, 0, 2, poison), rec(t, 0, 3, panelOpened(uuidN(3)))}
	res, err := w.WriteBatch(context.Background(), recs)
	require.NoError(t, err)
	require.True(t, res.Fallback)
	require.Len(t, db.calls, 4) // the batch, then one call per message
	require.Len(t, q.msgs, 1)
	require.Equal(t, "telemetry.events.dlq", q.msgs[0].Topic)
	require.Equal(t, "1", q.msgs[0].Headers["x-attempts"])
	require.Equal(t, []int64{1, 2, 3}, offsets(f.committed))
}

// An infrastructure error (PostgreSQL unreachable) is waited out: nothing is dead-lettered or committed while it
// lasts, longer than the 36 s of counted retries, and every event is written once it is back.
func TestNfrEvt_WriterWaitsOutAnOutage(t *testing.T) {
	down := 20 // failing calls before PostgreSQL comes back
	var mu sync.Mutex
	db := &fakeDB{fail: func([]map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		if down > 0 {
			down--
			return &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		}
		return nil
	}}
	var slept time.Duration
	f := &memFetcher{}
	q := &dlq{}
	w := newWriter(db, f, q, nil)
	w.Sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	res, err := w.WriteBatch(context.Background(), []kafka.Record{rec(t, 0, 1, panelOpened(uuidN(1))), rec(t, 0, 2, panelOpened(uuidN(2)))})
	require.NoError(t, err)
	require.True(t, res.Fallback)
	require.Empty(t, q.msgs)
	require.Greater(t, slept, 36*time.Second)
	require.Equal(t, []int64{1, 2}, offsets(f.committed))
	last := db.calls[len(db.calls)-2:]
	require.Equal(t, uuidN(1), last[0][0]["event_id"])
	require.Equal(t, uuidN(2), last[1][0]["event_id"])
}

// Run collects up to Batch messages per insert and stops cleanly when ctx ends, without committing an unwritten one.
func TestNfrEvt_WriterRunBatches(t *testing.T) {
	db := &fakeDB{}
	f := &memFetcher{}
	for i := range 7 {
		f.recs = append(f.recs, rec(t, 0, int64(i), panelOpened(uuidN(i))))
	}
	w := newWriter(db, f, &dlq{}, nil)
	w.Batch = 3
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.committed) == 3
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	db.mu.Lock()
	defer db.mu.Unlock()
	sizes := []int{}
	for _, c := range db.calls {
		sizes = append(sizes, len(c))
	}
	require.Equal(t, []int{3, 3, 1}, sizes)
	require.Equal(t, []int64{2, 5, 6}, offsets(f.committed))
}

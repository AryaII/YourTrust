//go:build integration

package telemetry

// Integration tests on the namespace's PostgreSQL (YT_TEST_PG_DSN) and, for the end-to-end case, Kafka
// (YT_TEST_KAFKA_BROKERS). The partition tests move the clock to the years 2040–2049 and remove every partition and
// row of those years before and after they run, so they can be run again. A clock that far ahead also applies the
// 90-day retention to the real days: partitions and default-partition rows of the test database older than the fake
// "today − 90 days" are dropped, as the job would do. Nothing else in the repository reads telemetry_events.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

var quiet = slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))

func newID() string { return uuid.NewString() }

func eventAt(id, at string) map[string]any {
	ev := panelOpened(id)
	ev["event_time"] = at
	return ev
}

// write inserts evs through the real writer (fast path) and fails on a dropped one.
func write(t *testing.T, pool *pgxpool.Pool, evs ...map[string]any) BatchResult {
	t.Helper()
	recs := make([]kafka.Record, len(evs))
	for i, ev := range evs {
		recs[i] = rec(t, 0, int64(i), ev)
	}
	w := &Writer{DB: pool, Fetcher: &memFetcher{}, DLQ: &dlq{}, Log: quiet, Sleep: noSleep}
	res, err := w.WriteBatch(context.Background(), recs)
	require.NoError(t, err)
	require.Zero(t, res.Dropped)
	return res
}

// whereIs returns the table each row of event id is stored in (empty: no row).
func whereIs(t *testing.T, pool *pgxpool.Pool, id string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"SELECT tableoid::regclass::text FROM telemetry_events WHERE event_id = $1 ORDER BY 1", id)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

func partitionExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", name).Scan(&ok))
	return ok
}

// clearFuture removes every partition and row of the years 2040–2049 (the fake clocks of these tests).
func clearFuture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'telemetry_events'::regclass AND c.relname ~ '^telemetry_events_p204[0-9]{5}$'`)
	require.NoError(t, err)
	var names []string
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		_, err := pool.Exec(ctx, "DROP TABLE "+n)
		require.NoError(t, err)
	}
	_, err = pool.Exec(ctx, "DELETE FROM telemetry_events_default WHERE event_time >= '2040-01-01T00:00:00Z'")
	require.NoError(t, err)
}

func partitionsAt(t *testing.T, pool *pgxpool.Pool, now time.Time) *Partitions {
	t.Helper()
	clk := clock.NewFake(now)
	// the real config_params row telemetry.retain_days (migration 0014, 90 days)
	return &Partitions{Pool: pool, Clock: clk, Params: params.New(pool, clk), Log: quiet}
}

// A redelivered batch and a duplicate inside one batch are written once (ON CONFLICT DO NOTHING on event_id).
func TestNfrEvt_WriterIsIdempotent_Integration(t *testing.T) {
	pool := testenv.PG(t)
	a, b := newID(), newID()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	res := write(t, pool, eventAt(a, at), eventAt(b, at), eventAt(a, at))
	require.EqualValues(t, 2, res.Inserted)
	res = write(t, pool, eventAt(a, at), eventAt(b, at)) // the same messages delivered again
	require.EqualValues(t, 0, res.Inserted)
	require.Len(t, whereIs(t, pool, a), 1)
	require.Len(t, whereIs(t, pool, b), 1)

	// the stored row is the event: props as jsonb, received_at defaulted for an event that has none
	var name, client string
	var props map[string]any
	var received time.Time
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT event_name, client, props, received_at FROM telemetry_events WHERE event_id = $1", a).
		Scan(&name, &client, &props, &received))
	require.Equal(t, "panel_opened", name)
	require.Equal(t, "plugin", client)
	require.Equal(t, map[string]any{"domain_hash": "0123456789abcdef"}, props)
	require.WithinDuration(t, time.Now(), received, time.Minute)
}

// A row PostgreSQL refuses goes to the dead-letter topic at once; the other events of its batch are written.
func TestNfrEvt_WriterPoisonRow_Integration(t *testing.T) {
	pool := testenv.PG(t)
	good1, bad, good2 := newID(), newID(), newID()
	now := time.Now().UTC().Format(time.RFC3339)
	f := &memFetcher{}
	q := &dlq{}
	w := &Writer{DB: pool, Fetcher: f, DLQ: q, Log: quiet, Sleep: noSleep}
	res, err := w.WriteBatch(context.Background(), []kafka.Record{
		rec(t, 0, 1, eventAt(good1, now)), rec(t, 0, 2, eventAt(bad, "0000-01-01T00:00:00Z")), rec(t, 0, 3, eventAt(good2, now))})
	require.NoError(t, err)
	require.True(t, res.Fallback)
	require.Len(t, q.msgs, 1)
	require.Equal(t, "1", q.msgs[0].Headers["x-attempts"]) // permanent: no retries
	require.Len(t, whereIs(t, pool, good1), 1)
	require.Len(t, whereIs(t, pool, good2), 1)
	require.Empty(t, whereIs(t, pool, bad))
	require.Equal(t, []int64{1, 2, 3}, offsets(f.committed))
}

// Ensure creates today's partition and the next 3 days ahead of time; a second run changes nothing.
func TestNfrEvt_PartitionsCreatedAhead_Integration(t *testing.T) {
	pool := testenv.PG(t)
	clearFuture(t, pool)
	t.Cleanup(func() { clearFuture(t, pool) })
	p := partitionsAt(t, pool, time.Date(2040, 1, 10, 12, 0, 0, 0, time.UTC))
	res, err := p.Ensure(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"telemetry_events_p20400110", "telemetry_events_p20400111", "telemetry_events_p20400112",
		"telemetry_events_p20400113"}, res.Created)
	res, err = p.Ensure(context.Background())
	require.NoError(t, err)
	require.Empty(t, res.Created)
	require.Empty(t, res.Dropped)
	require.False(t, partitionExists(t, pool, "telemetry_events_p20400114"))
}

// The day boundary is UTC midnight: the last microsecond of a day and the first of the next land in two partitions;
// an event written with a +08:00 offset lands on its UTC day.
func TestNfrEvt_DayBoundary_Integration(t *testing.T) {
	pool := testenv.PG(t)
	clearFuture(t, pool)
	t.Cleanup(func() { clearFuture(t, pool) })
	_, err := partitionsAt(t, pool, time.Date(2040, 2, 10, 23, 59, 59, 0, time.UTC)).Ensure(context.Background())
	require.NoError(t, err)
	last, first, beijing := newID(), newID(), newID()
	write(t, pool, eventAt(last, "2040-02-10T23:59:59.999999Z"), eventAt(first, "2040-02-11T00:00:00Z"),
		eventAt(beijing, "2040-02-11T07:59:59+08:00"))
	require.Equal(t, []string{"telemetry_events_p20400210"}, whereIs(t, pool, last))
	require.Equal(t, []string{"telemetry_events_p20400211"}, whereIs(t, pool, first))
	require.Equal(t, []string{"telemetry_events_p20400210"}, whereIs(t, pool, beijing))
}

// An event that arrived before its day had a partition waits in the default partition; Ensure moves it into the
// new partition in the same transaction (PostgreSQL would refuse the partition otherwise). An event far in the
// future stays in the default partition until its day comes within reach.
func TestNfrEvt_DefaultRowsMovedIntoNewPartition_Integration(t *testing.T) {
	pool := testenv.PG(t)
	clearFuture(t, pool)
	t.Cleanup(func() { clearFuture(t, pool) })
	early, far := newID(), newID()
	write(t, pool, eventAt(early, "2041-03-05T10:00:00Z"), eventAt(far, "2041-09-01T10:00:00Z"))
	require.Equal(t, []string{"telemetry_events_default"}, whereIs(t, pool, early))

	res, err := partitionsAt(t, pool, time.Date(2041, 3, 3, 0, 0, 0, 0, time.UTC)).Ensure(context.Background())
	require.NoError(t, err)
	require.Contains(t, res.Created, "telemetry_events_p20410305")
	require.EqualValues(t, 1, res.Moved)
	require.Equal(t, []string{"telemetry_events_p20410305"}, whereIs(t, pool, early))
	require.Equal(t, []string{"telemetry_events_default"}, whereIs(t, pool, far))

	// and a late event (its day is in the past but within the retention) gets its partition too
	late := newID()
	write(t, pool, eventAt(late, "2041-02-20T08:00:00Z"))
	res, err = partitionsAt(t, pool, time.Date(2041, 3, 3, 1, 0, 0, 0, time.UTC)).Ensure(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"telemetry_events_p20410220"}, res.Created)
	require.Equal(t, []string{"telemetry_events_p20410220"}, whereIs(t, pool, late))
}

// After 90 days a day's partition is dropped and default-partition rows that old are deleted.
func TestNfrEvt_RetentionDropsOldDays_Integration(t *testing.T) {
	pool := testenv.PG(t)
	clearFuture(t, pool)
	t.Cleanup(func() { clearFuture(t, pool) })
	_, err := partitionsAt(t, pool, time.Date(2042, 2, 1, 0, 0, 0, 0, time.UTC)).Ensure(context.Background())
	require.NoError(t, err)
	kept, old, oldDefault := newID(), newID(), newID()
	write(t, pool, eventAt(old, "2042-02-02T00:00:00Z"), eventAt(oldDefault, "2041-06-01T00:00:00Z"),
		eventAt(kept, "2042-02-09T00:00:00Z"))
	require.Equal(t, []string{"telemetry_events_default"}, whereIs(t, pool, oldDefault))

	// 2042-05-10 − 90 days = 2042-02-09: the days before it go, 2042-02-09 stays
	res, err := partitionsAt(t, pool, time.Date(2042, 5, 10, 3, 0, 0, 0, time.UTC)).Ensure(context.Background())
	require.NoError(t, err)
	for _, d := range []string{"20420201", "20420202", "20420203", "20420204"} {
		require.Contains(t, res.Dropped, "telemetry_events_p"+d)
		require.False(t, partitionExists(t, pool, "telemetry_events_p"+d))
	}
	require.GreaterOrEqual(t, res.Purged, int64(1))
	require.Empty(t, whereIs(t, pool, old))
	require.Empty(t, whereIs(t, pool, oldDefault))
	require.Equal(t, []string{"telemetry_events_p20420209"}, whereIs(t, pool, kept)) // moved out of default, kept
	require.True(t, partitionExists(t, pool, "telemetry_events_p20420513"))
}

func smallPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p
}

// AGENTS.md §8: both write paths on a pool of 2 connections with 12 at once. 12 partition jobs: no deadlock, every
// partition created exactly once, no error. 12 writer batches of the same events plus their own: each row once.
func TestNfrEvt_PoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	pool := smallPool(t)
	clearFuture(t, pool)
	t.Cleanup(func() { clearFuture(t, pool) })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var mu sync.Mutex
	created := map[string]int{}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// each job reads telemetry.retain_days on the same 2-connection pool before its DDL transactions
			res, err := partitionsAt(t, pool, time.Date(2043, 1, 1, 0, 0, 0, 0, time.UTC)).Ensure(ctx)
			assert.NoError(t, err)
			mu.Lock()
			for _, n := range res.Created {
				created[n]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	require.Equal(t, map[string]int{"telemetry_events_p20430101": 1, "telemetry_events_p20430102": 1,
		"telemetry_events_p20430103": 1, "telemetry_events_p20430104": 1}, created)

	shared := newID()
	own := make([]string, 12)
	for i := range own {
		own[i] = newID()
	}
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs := []kafka.Record{rec(t, 0, 1, eventAt(shared, "2043-01-02T10:00:00Z")), rec(t, 0, 2, eventAt(own[i], "2043-01-02T10:00:00Z"))}
			w := &Writer{DB: pool, Fetcher: &memFetcher{}, DLQ: &dlq{}, Log: quiet, Sleep: noSleep}
			res, err := w.WriteBatch(ctx, recs)
			assert.NoError(t, err)
			assert.False(t, res.Fallback)
		}()
	}
	wg.Wait()
	require.Equal(t, []string{"telemetry_events_p20430102"}, whereIs(t, pool, shared))
	for _, id := range own {
		require.Len(t, whereIs(t, pool, id), 1)
	}
}

// End to end through Kafka: POST /api/v1/events → <ns>.telemetry.events → telemetry-writer → telemetry_events, the
// same batch posted twice is stored once.
func TestNfrEvt_EndToEndThroughKafka_Integration(t *testing.T) {
	brokers := kafka.Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	pool := testenv.PG(t)
	n := ns.NS(os.Getenv("YT_NS"))
	prod := kafka.NewWriter(brokers)
	t.Cleanup(func() { _ = prod.Close() })

	e := httpx.NewEngine(quiet)
	httpx.Mount(e, []httpx.Module{Module(Deps{Producer: prod, NS: n, Clock: clock.Real{}, Gates: auth.Gates{User: fakeVerifier{}},
		Params: params.New(pool, clock.Real{}), Log: quiet})})
	a, b, old := newID(), newID(), newID()
	evA := panelOpened(a)
	evA["event_time"] = time.Now().UTC().Format(time.RFC3339Nano)
	evB := map[string]any{"event_id": b, "event_name": "login_prompted", "event_time": time.Now().UTC().Format(time.RFC3339Nano),
		"client": "web", "props": map[string]any{"trigger": "vote"}}
	// CI-D-013 (1): older than telemetry.retain_days (90 in config_params) → dropped at ingest, never stored
	evOld := eventAt(old, time.Now().UTC().AddDate(0, 0, -92).Format(time.RFC3339Nano))
	body, _ := json.Marshal(map[string]any{"events": []any{evA, evB, evOld}})
	for range 2 {
		w := post(e, string(body), "good")
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		require.JSONEq(t, `{"accepted":2,"dropped":1}`, w.Body.String())
	}

	group := n.Group(GroupWriter + "-test-" + strings.ReplaceAll(newID(), "-", "")[:12])
	f := kafka.NewReader(brokers, n.Topic(Topic), group)
	t.Cleanup(func() { _ = f.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	wr := &Writer{DB: pool, Fetcher: f, Log: quiet, Linger: 200 * time.Millisecond}
	done := make(chan error, 1)
	go func() { done <- wr.Run(ctx) }()
	require.Eventually(t, func() bool { return len(whereIs(t, pool, a)) == 1 && len(whereIs(t, pool, b)) == 1 },
		80*time.Second, 200*time.Millisecond)
	cancel()
	<-done
	require.Len(t, whereIs(t, pool, a), 1)
	require.Empty(t, whereIs(t, pool, old))
	var uid *string
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT user_id FROM telemetry_events WHERE event_id = $1", b).Scan(&uid))
	require.NotNil(t, uid)
	require.Equal(t, "01JG0000000000000000000000", strings.TrimSpace(*uid))
}

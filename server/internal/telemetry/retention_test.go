package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// fakeParams answers telemetry.retain_days with days, or err.
type fakeParams struct {
	days int64
	err  error
	keys *[]string // the keys read, when set
}

func (f fakeParams) Int(_ context.Context, key string) (int64, error) {
	if f.keys != nil {
		*f.keys = append(*f.keys, key)
	}
	if f.err != nil {
		return 0, f.err
	}
	return f.days, nil
}

func eventTimed(id, at string) map[string]any {
	ev := panelOpened(id)
	ev["event_time"] = at
	return ev
}

// CI-D-013 (1): postEvents stores a client event only when its event_time lies between the retention cut (start of
// the UTC day today − telemetry.retain_days) and now + 24 h, both ends included; the rest is dropped as
// out_of_range, counted, and the other events of the batch still go through. testNow = 2026-12-27T15:04:05Z.
func TestNfrEvt_EventTimeWindow(t *testing.T) {
	cases := []struct {
		name string
		days int64
		at   string
		keep bool
	}{
		{"now", 90, "2026-12-27T15:04:05Z", true},
		{"exactly 24 h ahead", 90, "2026-12-28T15:04:05Z", true},
		{"24 h and 1 ms ahead", 90, "2026-12-28T15:04:05.001Z", false},
		{"24 h ahead in another offset", 90, "2026-12-28T23:04:05+08:00", true},
		{"year 2099", 90, "2099-01-01T00:00:00Z", false},
		{"cut, 90 days before today 00:00 UTC", 90, "2026-09-28T00:00:00Z", true},
		{"1 ms before the cut", 90, "2026-09-27T23:59:59.999Z", false},
		{"the cut in +08:00 is the day before in UTC", 90, "2026-09-28T07:59:59+08:00", false},
		{"year 0001", 90, "0001-01-01T00:00:00Z", false},
		{"retain 30: day 30 kept", 30, "2026-11-27T00:00:00Z", true},
		{"retain 30: day 31 dropped", 30, "2026-11-26T23:59:59Z", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &fakeProducer{}
			in := newIngest(p, nil)
			in.Params = fakeParams{days: c.days}
			res := in.Accept(context.Background(), rawItems(t, eventTimed(uuidN(1), c.at), panelOpened(uuidN(2))), nil)
			if c.keep {
				require.Equal(t, Result{Accepted: 2}, res)
				return
			}
			require.Equal(t, Result{Accepted: 1, Dropped: 1, Reasons: map[string]int{DropOutOfRange: 1}}, res)
			require.Len(t, p.msgs, 1)
			require.Equal(t, uuidN(2), p.msgs[0].Key)
		})
	}
}

// The retention is read from config_params telemetry.retain_days. If it cannot be read (or is out of bounds), the
// call still succeeds, only the 24 h ahead rule applies, and one WARN line says so.
func TestNfrEvt_EventTimeWindowWithoutRetention(t *testing.T) {
	for name, pr := range map[string]ParamReader{
		"read error": fakeParams{err: errors.New("db down")},
		"zero":       fakeParams{days: 0},
		"too large":  fakeParams{days: MaxRetainDays + 1},
		"no reader":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			p := &fakeProducer{}
			var logs bytes.Buffer
			in := newIngest(p, &logs)
			in.Params = pr
			old := eventTimed(uuidN(1), "2020-01-01T00:00:00Z") // kept: no lower bound without the retention
			future := eventTimed(uuidN(2), "2026-12-29T00:00:00Z")
			res := in.Accept(context.Background(), rawItems(t, old, future), nil)
			require.Equal(t, Result{Accepted: 1, Dropped: 1, Reasons: map[string]int{DropOutOfRange: 1}}, res)
			require.Equal(t, uuidN(1), p.msgs[0].Key)
			require.Contains(t, logs.String(), "telemetry retention unreadable")
		})
	}
	var keys []string
	in := newIngest(&fakeProducer{}, nil)
	in.Params = fakeParams{days: 90, keys: &keys}
	in.Accept(context.Background(), rawItems(t, panelOpened(uuidN(1))), nil)
	require.Equal(t, []string{"telemetry.retain_days"}, keys)
}

// Partitions.Ensure reads telemetry.retain_days before it touches the database; if the value is missing or out of
// bounds it fails and changes nothing (Pool is nil here: any database call would panic).
func TestNfrEvt_PartitionsNeedTheRetention(t *testing.T) {
	for name, pr := range map[string]ParamReader{
		"read error": fakeParams{err: errors.New("db down")},
		"negative":   fakeParams{days: -1},
		"no reader":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			p := &Partitions{Clock: clock.NewFake(testNow), Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)), Params: pr}
			_, err := p.Ensure(context.Background())
			require.ErrorContains(t, err, "telemetry retention")
		})
	}
}

// blockingParams waits until its context ends (a database that hangs), counting the reads.
type blockingParams struct{ reads *int }

func (b blockingParams) Int(ctx context.Context, _ string) (int64, error) {
	*b.reads++
	<-ctx.Done()
	return 0, ctx.Err()
}

// A hanging database never stalls postEvents: the read is bounded by RetainReadTimeout, then for RetainBackoff the
// calls apply only the 24 h rule without reading again (one WARN line, not one per call); after that it reads again.
func TestNfrEvt_RetentionReadIsBoundedAndBacksOff(t *testing.T) {
	reads := 0
	var logs bytes.Buffer
	in := newIngest(&fakeProducer{}, &logs)
	fc := clock.NewFake(testNow)
	in.Clock = fc
	in.Params = blockingParams{reads: &reads}
	items := rawItems(t, eventTimed(uuidN(1), "2020-01-01T00:00:00Z"), eventTimed(uuidN(2), "2026-12-29T00:00:00Z"))

	start := time.Now()
	res := in.Accept(context.Background(), items, nil)
	require.Less(t, time.Since(start), RetainReadTimeout+time.Second)
	require.Equal(t, Result{Accepted: 1, Dropped: 1, Reasons: map[string]int{DropOutOfRange: 1}}, res)
	require.Equal(t, 1, reads)

	for range 5 {
		fc.Advance(5 * time.Second)
		start = time.Now()
		in.Accept(context.Background(), items, nil)
		require.Less(t, time.Since(start), 100*time.Millisecond) // no read inside the backoff
	}
	require.Equal(t, 1, reads)
	require.Equal(t, 1, strings.Count(logs.String(), "telemetry retention unreadable"))

	fc.Advance(5 * time.Second) // 30 s after the failure
	in.Accept(context.Background(), items, nil)
	require.Equal(t, 2, reads)

	// a recovered read ends the backoff at once
	in.Params = fakeParams{days: 90}
	fc.Advance(RetainBackoff)
	res = in.Accept(context.Background(), items, nil)
	require.Equal(t, Result{Dropped: 2, Reasons: map[string]int{DropOutOfRange: 2}}, res)
}

// A batch with no valid event does not read the retention.
func TestNfrEvt_RetentionReadOnlyForValidEvents(t *testing.T) {
	var keys []string
	in := newIngest(&fakeProducer{}, nil)
	in.Params = fakeParams{days: 90, keys: &keys}
	unknown := panelOpened(uuidN(1))
	unknown["event_name"] = "page_scrolled"
	res := in.Accept(context.Background(), rawItems(t, unknown, 42), nil)
	require.Equal(t, 2, res.Dropped)
	require.Empty(t, keys)
}

// Ingest and the partition job share one cut: the start of the UTC day today − retain.
func TestNfrEvt_RetentionCut(t *testing.T) {
	require.Equal(t, time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC), retentionCut(testNow, 90))
	late := time.Date(2026, 12, 28, 6, 0, 0, 0, time.FixedZone("CST", 8*3600)) // 2026-12-27T22:00Z
	require.Equal(t, time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC), retentionCut(late, 1))
}

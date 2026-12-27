package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/telemetry/telemetrydb"
)

const (
	// GroupWriter is the consumer group of events/topics.yaml (plain name; ns.Group adds the namespace).
	GroupWriter = "telemetry-writer"
	// DefaultBatch is the batch of events/topics.yaml: up to 500 events per transaction.
	DefaultBatch = 500
	// DefaultLinger is how long the writer waits for more messages after the first one of a batch.
	DefaultLinger = time.Second
)

// Writer is the telemetry-writer consumer: it reads telemetry.events and inserts the events into telemetry_events,
// up to Batch per statement (one statement = one transaction), INSERT ... ON CONFLICT DO NOTHING on
// (event_id, event_time), so a redelivered message or a duplicate event_id is written once (PRD 12.1 去重).
//
// The batch is the fast path. When a batch insert fails for any reason, the writer handles that batch's messages
// again one at a time through kafka.Consumer.Process, which applies events/README.md rule 3 exactly: an
// infrastructure error is retried without limit and not counted, any other error counts and goes to
// telemetry.events.dlq after the third retry, the offset is committed only after the row or the dead letter is
// acknowledged. So one bad message cannot block or drop the 499 others, and an outage loses nothing.
//
// A message that is not a valid telemetry event (telemetry.v1.json) is dropped and counted in the log, the same rule
// as postEvents (PRD 12.3 step 3); server events produced by the telemetry bridges are checked the same way.
type Writer struct {
	DB      telemetrydb.DBTX // the pool
	Fetcher kafka.Fetcher
	DLQ     kafka.Producer // nil in unit tests: counted errors are then retried for ever (kafka.Consumer)
	Log     *slog.Logger
	Clock   clock.Clock // nil = the wall clock
	Sleep   kafka.Sleep // nil = kafka.RealSleep
	Retry   []time.Duration
	Batch   int           // 0 = DefaultBatch
	Linger  time.Duration // 0 = DefaultLinger
	Schema  *Schema       // nil = Contract()
}

// BatchResult is what one WriteBatch did (for the log and the tests).
type BatchResult struct {
	Inserted int64 // rows new in telemetry_events
	Dropped  int   // messages that are not valid telemetry events
	Fallback bool  // the batch insert failed and the messages went one by one
}

func (w *Writer) schema() *Schema {
	if w.Schema != nil {
		return w.Schema
	}
	return Contract()
}

// Run consumes until ctx ends and returns ctx.Err().
func (w *Writer) Run(ctx context.Context) error {
	size := w.Batch
	if size <= 0 {
		size = DefaultBatch
	}
	linger := w.Linger
	if linger <= 0 {
		linger = DefaultLinger
	}
	for {
		first, err := w.Fetcher.Fetch(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			w.Log.ErrorContext(ctx, "kafka fetch failed", "group", GroupWriter, "err", err.Error())
			if w.sleep(ctx, time.Second) != nil {
				return ctx.Err()
			}
			continue
		}
		recs := append(make([]kafka.Record, 0, size), first)
		lctx, cancel := context.WithTimeout(ctx, linger)
		for len(recs) < size {
			r, err := w.Fetcher.Fetch(lctx)
			if err != nil {
				if ctx.Err() == nil && lctx.Err() == nil {
					w.Log.WarnContext(ctx, "kafka fetch failed; writing the batch so far", "group", GroupWriter, "err", err.Error())
				}
				break
			}
			recs = append(recs, r)
		}
		cancel()
		if ctx.Err() != nil {
			return ctx.Err() // nothing committed: the batch is delivered again after the restart
		}
		res, err := w.WriteBatch(ctx, recs)
		if err != nil {
			return err
		}
		w.Log.DebugContext(ctx, "telemetry batch written", "messages", len(recs), "inserted", res.Inserted,
			"dropped", res.Dropped, "fallback", res.Fallback)
	}
}

// WriteBatch writes recs and commits their offsets. It returns only ctx.Err().
func (w *Writer) WriteBatch(ctx context.Context, recs []kafka.Record) (BatchResult, error) {
	var res BatchResult
	rows := make([]map[string]any, 0, len(recs))
	type drop struct {
		r   kafka.Record
		err error
	}
	var drops []drop // logged once the batch is written; on the slow path Handle logs them instead
	for _, r := range recs {
		ev, err := w.parse(r)
		if err != nil {
			drops = append(drops, drop{r, err})
			res.Dropped++
			continue
		}
		rows = append(rows, ev)
	}
	defer func() {
		if !res.Fallback {
			for _, d := range drops {
				w.dropped(ctx, d.r, d.err)
			}
		}
	}()
	if len(rows) > 0 {
		n, err := w.insert(ctx, rows)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			w.Log.WarnContext(ctx, "telemetry batch insert failed; writing its messages one by one", "group", GroupWriter,
				"messages", len(recs), "err", err.Error())
			res.Fallback, res.Dropped = true, 0
			return res, w.oneByOne(ctx, recs)
		}
		res.Inserted = n
	}
	// commit the last offset of each partition in the batch, in the order they were read
	last := map[int]kafka.Record{}
	var order []int
	for _, r := range recs {
		if _, seen := last[r.Partition]; !seen {
			order = append(order, r.Partition)
		}
		last[r.Partition] = r
	}
	for _, p := range order {
		r := last[p]
		if err := w.Fetcher.Commit(ctx, r); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			w.Log.WarnContext(ctx, "kafka commit failed; the batch will be redelivered and skipped as duplicates",
				"group", GroupWriter, "topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "err", err.Error())
		}
	}
	return res, nil
}

// oneByOne is the slow path: rule 3 per message through kafka.Consumer.Process (which commits each message).
func (w *Writer) oneByOne(ctx context.Context, recs []kafka.Record) error {
	c := &kafka.Consumer{Group: GroupWriter, Fetcher: w.Fetcher, Handle: w.Handle, Log: w.Log, Retry: w.Retry,
		Sleep: w.Sleep, Clock: w.Clock, DLQ: w.DLQ}
	for _, r := range recs {
		if err := c.Process(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// Handle writes one message (the kafka.Handler of the slow path). An invalid event is dropped (nil).
func (w *Writer) Handle(ctx context.Context, r kafka.Record) error {
	ev, err := w.parse(r)
	if err != nil {
		w.dropped(ctx, r, err)
		return nil
	}
	_, err = w.insert(ctx, []map[string]any{ev})
	if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && strings.HasPrefix(pe.Code, "22") {
		// SQLSTATE class 22 (data exception): PostgreSQL refuses this row's values, for example an event_time in
		// year 0000 that RFC 3339 allows; retrying cannot help, so it goes to the dead-letter topic at once.
		return kafka.Permanent(err)
	}
	return err
}

// parse decodes and validates one message value. The validated object has only the schema's properties
// (unevaluatedProperties: false), named like the columns of telemetry_events, so it is the row as it is.
func (w *Writer) parse(r kafka.Record) (map[string]any, error) {
	var ev map[string]any
	if err := decode(r.Value, &ev); err != nil {
		return nil, errors.New("not a JSON object")
	}
	if ev == nil {
		return nil, errors.New("not a JSON object")
	}
	if err := w.schema().Validate(ev); err != nil {
		return nil, err
	}
	return ev, nil
}

func (w *Writer) insert(ctx context.Context, rows []map[string]any) (int64, error) {
	b, err := json.Marshal(rows)
	if err != nil {
		return 0, kafka.Permanent(err)
	}
	return telemetrydb.New(w.DB).InsertEvents(ctx, b)
}

// dropped logs one dropped message: its position and the rule it broke, never its value (props, ids).
func (w *Writer) dropped(ctx context.Context, r kafka.Record, cause error) {
	w.Log.WarnContext(ctx, "telemetry message dropped", "group", GroupWriter, "topic", r.Topic,
		"partition", r.Partition, "offset", r.Offset, "reason", cause.Error())
}

func (w *Writer) sleep(ctx context.Context, d time.Duration) error {
	if w.Sleep != nil {
		return w.Sleep(ctx, d)
	}
	return kafka.RealSleep(ctx, d)
}

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

const (
	// Topic is the telemetry topic of events/topics.yaml (plain name; ns.Topic adds the namespace).
	Topic = "telemetry.events"
	// MaxBatch is TelemetryBatch.maxItems (PRD 12.3: at most 50 events per call).
	MaxBatch = 50
	// MaxBody bounds a postEvents body: 50 events with their small props fit in a fraction of it.
	MaxBody = 256 << 10
	// DefaultProduceTimeout bounds the Kafka write of one batch, so a slow broker never holds the request long.
	DefaultProduceTimeout = 2 * time.Second
)

// Drop reasons, counted per batch and logged (never an error to the client: PRD 12.3 step 3).
const (
	DropUnknownEvent = "unknown_event"     // event_name is not in the schema
	DropInvalid      = "invalid"           // the event does not match its schema branch
	DropServerOnly   = "server_only"       // a valid event whose x-clients has neither plugin nor web
	DropOutOfRange   = "out_of_range"      // event_time before the retention or more than 24 h ahead (CI-D-013 (1))
	DropQueue        = "queue_unavailable" // Kafka did not acknowledge the message
)

// uploadClients are the clients postEvents accepts events from (telemetry.v1.json description).
var uploadClients = []string{"plugin", "web"}

// Result is the outcome of one batch: TelemetryAccepted plus the drop reasons for the log.
type Result struct {
	Accepted int
	Dropped  int
	Reasons  map[string]int
}

func (r *Result) drop(reason string) {
	r.Dropped++
	if r.Reasons == nil {
		r.Reasons = map[string]int{}
	}
	r.Reasons[reason]++
}

// Ingest validates a batch from a client and produces the valid events to telemetry.events (PRD 12.3 steps 2–4).
type Ingest struct {
	Producer kafka.Producer // nil = no broker configured: every valid event is dropped as queue_unavailable
	NS       ns.NS
	Clock    clock.Clock
	Log      *slog.Logger
	Params   ParamReader   // telemetry.retain_days; unreadable = only the 24 h ahead rule applies (see Accept)
	Schema   *Schema       // nil = Contract()
	Timeout  time.Duration // 0 = DefaultProduceTimeout

	mu       sync.Mutex
	failedAt time.Time // last failed retention read: no new read (and no new WARN) for RetainBackoff after it
}

const (
	// RetainReadTimeout bounds the retention read on the postEvents path: a hanging database never holds a telemetry
	// request longer than this (PRD 12.1: telemetry never breaks the main flow).
	RetainReadTimeout = 200 * time.Millisecond
	// RetainBackoff: after a failed read, postEvents applies only the 24 h rule for this long without asking again.
	RetainBackoff = 30 * time.Second
)

// earliest returns the retention cut for now, or the zero time (no lower bound) when the retention cannot be read.
// A failed read is remembered for RetainBackoff, so a database outage costs one bounded read and one WARN line per
// 30 s, not one per request. A successful read is cached for 30 s by params.Reader.
func (in *Ingest) earliest(ctx context.Context, now time.Time) time.Time {
	in.mu.Lock()
	backoff := !in.failedAt.IsZero() && now.Sub(in.failedAt) < RetainBackoff && !now.Before(in.failedAt)
	in.mu.Unlock()
	if backoff {
		return time.Time{}
	}
	rctx, cancel := context.WithTimeout(ctx, RetainReadTimeout)
	defer cancel()
	days, err := retainDays(rctx, in.Params)
	in.mu.Lock()
	defer in.mu.Unlock()
	if err != nil {
		in.failedAt = now
		in.Log.WarnContext(ctx, "telemetry retention unreadable; only the ahead rule applies", "err", err.Error())
		return time.Time{}
	}
	in.failedAt = time.Time{}
	return retentionCut(now, days)
}

// ParseBatch checks the TelemetryBatch shape (an object whose events is an array of 1 to 50 items) and returns the
// raw items. A bad shape is 400 VALIDATION_FAILED; the items themselves are checked by Accept, one by one.
func ParseBatch(body []byte) ([]json.RawMessage, error) {
	if len(body) > MaxBody {
		return nil, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"})
	}
	var req struct {
		Events *[]json.RawMessage `json:"events"`
	}
	if !bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{")) || json.Unmarshal(body, &req) != nil {
		return nil, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	switch {
	case req.Events == nil:
		return nil, yterr.Validation("缺少埋点事件", yterr.FieldError{Field: "events", Rule: "required", Message: "缺少 events"})
	case len(*req.Events) == 0:
		return nil, yterr.Validation("至少上报 1 条埋点事件", yterr.FieldError{Field: "events", Rule: "min_items", Message: "至少 1 条"})
	case len(*req.Events) > MaxBatch:
		return nil, yterr.Validation("一次最多上报 50 条埋点事件", yterr.FieldError{Field: "events", Rule: "max_items", Message: "一次最多 50 条"})
	}
	return *req.Events, nil
}

// Accept validates each item and produces the valid ones. userID is the caller from the token (nil for a guest): it
// replaces any user_id in the body ("user_id comes from the token, never from the body"); received_at is set here
// (PRD 12.1). Items that fail are dropped and counted. Accept never fails: a Kafka outage drops the events.
//
// CI-D-013 (1): a valid event whose event_time is before the retention cut (the start of the UTC day
// today − telemetry.retain_days, the cut the partition job drops at) or more than MaxAhead after now is dropped as
// out_of_range. If the retention cannot be read within RetainReadTimeout, only the MaxAhead rule applies (for
// RetainBackoff) and the partition job removes what is too old: telemetry never fails or stalls over a parameter.
// Server events reach telemetry.events through the outbox, never through Accept, so this check never sees them.
func (in *Ingest) Accept(ctx context.Context, items []json.RawMessage, userID *string) Result {
	s := in.Schema
	if s == nil {
		s = Contract()
	}
	clockNow := in.Clock.Now().UTC()
	now := clockNow.Format(time.RFC3339Nano)
	tr := timeRange{latest: clockNow.Add(MaxAhead)}
	cutRead := false // the retention is read once, when the first valid event needs it
	var res Result
	msgs := make([]kafka.Message, 0, len(items))
	for _, raw := range items {
		var ev map[string]any
		if decode(raw, &ev) != nil || ev == nil {
			res.drop(DropInvalid)
			continue
		}
		delete(ev, "user_id")
		delete(ev, "received_at")
		if userID != nil {
			ev["user_id"] = *userID
		}
		ev["received_at"] = now
		name, _ := ev["event_name"].(string)
		if err := s.Validate(ev); err != nil {
			if !s.Known(name) {
				res.drop(DropUnknownEvent)
			} else {
				res.drop(DropInvalid)
			}
			continue
		}
		if !slices.ContainsFunc(s.Clients(name), func(c string) bool { return slices.Contains(uploadClients, c) }) {
			res.drop(DropServerOnly)
			continue
		}
		if !cutRead {
			tr.earliest, cutRead = in.earliest(ctx, clockNow), true
		}
		if !tr.contains(ev["event_time"]) {
			res.drop(DropOutOfRange)
			continue
		}
		value, err := json.Marshal(ev)
		if err != nil {
			res.drop(DropInvalid)
			continue
		}
		id, _ := ev["event_id"].(string)
		msgs = append(msgs, kafka.Message{Topic: in.NS.Topic(Topic), Key: id, Value: value})
	}
	res.Accepted = len(msgs)
	if len(msgs) > 0 {
		in.produce(ctx, msgs, &res)
	}
	if res.Dropped > 0 {
		in.Log.InfoContext(ctx, "telemetry events dropped", "accepted", res.Accepted, "dropped", res.Dropped,
			"reasons", res.Reasons)
	}
	return res
}

// timeRange is the event_time window postEvents stores: [earliest, latest]; a zero earliest has no lower bound.
type timeRange struct{ earliest, latest time.Time }

// contains reports whether v, an event_time the schema already accepted as RFC 3339, lies in the window.
func (r timeRange) contains(v any) bool {
	str, _ := v.(string)
	t, err := time.Parse(time.RFC3339Nano, str)
	if err != nil {
		return false
	}
	return !t.After(r.latest) && (r.earliest.IsZero() || !t.Before(r.earliest))
}

// produce writes msgs; a message Kafka did not acknowledge moves from accepted to dropped (best effort, PRD 12.1:
// telemetry never breaks the main flow, and 202 is the only success answer the contract has).
func (in *Ingest) produce(ctx context.Context, msgs []kafka.Message, res *Result) {
	if in.Producer == nil {
		for range msgs {
			res.Accepted--
			res.drop(DropQueue)
		}
		return
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = DefaultProduceTimeout
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	var first error
	for _, err := range in.Producer.Produce(pctx, msgs) {
		if err != nil {
			res.Accepted--
			res.drop(DropQueue)
			if first == nil {
				first = err
			}
		}
	}
	if first != nil {
		in.Log.WarnContext(ctx, "telemetry produce failed; events dropped", "topic", in.NS.Topic(Topic),
			"failed", res.Reasons[DropQueue], "err", first.Error())
	}
}

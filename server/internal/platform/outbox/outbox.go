package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox/outboxdb"
)

// Topics of events/topics.yaml that agent A produces to.
const (
	TopicLedger = "ledger.events"
	TopicBounty = "bounty.events"
)

// Producers (envelope.producer).
const (
	ProducerServer = "server"
	ProducerWorker = "worker"
)

// Event is one domain event. Payload must match its branch in events/schemas/domain-events.v1.json.
type Event struct {
	Topic         string
	EventType     string // noun.verb_past
	Version       int32  // event_version, 1 unless the schema says otherwise
	AggregateType string
	AggregateID   string
	PartitionKey  string
	Payload       any
}

// Envelope is the message the relay publishes (events/schemas/envelope.v1.json).
type Envelope struct {
	EventID       uuid.UUID `json:"event_id"`
	EventType     string    `json:"event_type"`
	EventVersion  int32     `json:"event_version"`
	OccurredAt    time.Time `json:"occurred_at"`
	AggregateType string    `json:"aggregate_type"`
	AggregateID   string    `json:"aggregate_id"`
	RequestID     *string   `json:"request_id"`
	Producer      string    `json:"producer"`
	Payload       any       `json:"payload"`
}

// Writer inserts outbox rows. It never talks to Kafka.
type Writer struct {
	Producer string
	Clock    clock.Clock
}

// Write inserts e into outbox_events using db (the business transaction) and returns the event id.
func (w Writer) Write(ctx context.Context, db outboxdb.DBTX, e Event) (uuid.UUID, error) {
	if e.Version == 0 {
		e.Version = 1
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return uuid.Nil, err
	}
	env := Envelope{
		EventID: id, EventType: e.EventType, EventVersion: e.Version,
		OccurredAt:    w.Clock.Now().UTC().Truncate(time.Millisecond),
		AggregateType: e.AggregateType, AggregateID: e.AggregateID,
		Producer: w.Producer, Payload: e.Payload,
	}
	headers := map[string]string{"event-type": e.EventType, "event-version": strconv.Itoa(int(e.Version))}
	if rid := logging.RequestID(ctx); rid != "" {
		if len(rid) > 64 {
			rid = rid[:64]
		}
		env.RequestID = &rid
		headers["x-request-id"] = rid
	}
	body, err := json.Marshal(env)
	if err != nil {
		return uuid.Nil, fmt.Errorf("outbox %s: %w", e.EventType, err)
	}
	hdr, _ := json.Marshal(headers)
	err = outboxdb.New(db).InsertOutboxEvent(ctx, outboxdb.InsertOutboxEventParams{
		ID: id, AggregateType: e.AggregateType, AggregateID: e.AggregateID, EventType: e.EventType,
		EventVersion: e.Version, Topic: e.Topic, PartitionKey: e.PartitionKey, Payload: body, Headers: hdr,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("outbox %s: %w", e.EventType, err)
	}
	return id, nil
}

// CountPending returns the number of outbox rows not yet relayed (status pending): the outbox_pending gauge of the
// worker (platform/metrics, CI-O-010), read at scrape time.
func CountPending(ctx context.Context, db outboxdb.DBTX) (int64, error) {
	return outboxdb.New(db).CountPendingOutboxEvents(ctx)
}

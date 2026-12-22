package main

// Agent D (owner decision 2026-12-22, pulled forward from M5): the ai-task-dispatcher consumer group of
// events/topics.yaml. It turns bounty.submitted into ai.precheck_requested and bounty.published (mode=ai) into
// ai.verify_requested. Registered from init.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Names from events/topics.yaml and events/schemas/domain-events.v1.json.
const (
	groupAITaskDispatcher = "ai-task-dispatcher"
	topicBountyEvents     = "bounty.events"
	topicAITasks          = "ai.tasks"
	eventBountySubmitted  = "bounty.submitted"
	eventBountyPublished  = "bounty.published"
	eventPrecheckRequest  = "ai.precheck_requested"
	eventVerifyRequest    = "ai.verify_requested"
)

func init() {
	register(Job{Name: groupAITaskDispatcher, Run: runAIDispatcher})
}

func runAIDispatcher(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicBountyEvents), n.Group(groupAITaskDispatcher))
	defer func() { _ = f.Close() }()
	disp := &aiDispatcher{Pool: d.Pool, Clock: clock.Real{}, NewID: ids.NewULID}
	c := &kafka.Consumer{Group: groupAITaskDispatcher, Fetcher: f, Handle: disp.Handle,
		Log: d.Log.With("job", groupAITaskDispatcher)}
	return c.Run(ctx)
}

// aiDispatcher is the handler of group ai-task-dispatcher.
//
//   - bounty.submitted → one ai.precheck_requested (round = the submission's seq);
//   - bounty.published with mode=ai → one ai.verify_requested (unused until the AI-agent batch: mode=ai publishes are
//     refused before that, milestone-plan §3);
//   - everything else (mode=human, other bounty events) → nothing.
//
// The task is an outbox row with a new task_id, written in the same transaction as the processed_events row of the
// source event_id: a redelivered or replayed source event writes nothing, and the relay publishes the task like any
// other row, so a Kafka outage between this group and ai.tasks loses nothing either.
type aiDispatcher struct {
	Pool  db.Beginner
	Clock clock.Clock
	NewID func() string
}

// envelopeIn is the part of the domain envelope (events/schemas/envelope.v1.json) the dispatcher reads.
type envelopeIn struct {
	EventID   uuid.UUID       `json:"event_id"`
	EventType string          `json:"event_type"`
	Version   int             `json:"event_version"`
	RequestID *string         `json:"request_id"`
	Payload   json.RawMessage `json:"payload"`
}

// bountySubmitted is the bounty.submitted payload.
type bountySubmitted struct {
	BountyID     string `json:"bounty_id"`
	SubmissionID string `json:"submission_id"`
	Seq          int    `json:"seq"`
}

// bountyPublished is the part of the bounty.published payload the dispatcher reads.
type bountyPublished struct {
	BountyID string `json:"bounty_id"`
	Mode     string `json:"mode"`
}

// precheckRequested is the ai.precheck_requested payload (additionalProperties: false).
type precheckRequested struct {
	TaskID       string `json:"task_id"`
	BountyID     string `json:"bounty_id"`
	SubmissionID string `json:"submission_id"`
	Round        int    `json:"round"`
}

// verifyRequested is the ai.verify_requested payload (additionalProperties: false).
type verifyRequested struct {
	TaskID   string `json:"task_id"`
	BountyID string `json:"bounty_id"`
}

var errMalformed = errors.New("malformed bounty event")

func malformed(what string) error { return kafka.Permanent(fmt.Errorf("%w: %s", errMalformed, what)) }

// Handle implements kafka.Handler.
func (a *aiDispatcher) Handle(ctx context.Context, r kafka.Record) error {
	var env envelopeIn
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return malformed("envelope is not JSON")
	}
	if env.EventID == uuid.Nil || env.EventType == "" {
		return malformed("envelope without event_id or event_type")
	}
	// events/README.md rule 5: a new event_version needs code here first; until then it is not guessed at.
	if (env.EventType == eventBountySubmitted || env.EventType == eventBountyPublished) && env.Version != 1 {
		return malformed("unsupported event_version")
	}
	var task outbox.Event
	switch env.EventType {
	case eventBountySubmitted:
		var p bountySubmitted
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return malformed("bounty.submitted payload is not an object")
		}
		if !ids.ValidULID(p.BountyID) || !ids.ValidULID(p.SubmissionID) || p.Seq < 1 || p.Seq > 3 {
			return malformed("bounty.submitted payload fails the schema")
		}
		task = outbox.Event{EventType: eventPrecheckRequest, AggregateID: p.BountyID,
			Payload: precheckRequested{TaskID: a.NewID(), BountyID: p.BountyID, SubmissionID: p.SubmissionID, Round: p.Seq}}
	case eventBountyPublished:
		var p bountyPublished
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return malformed("bounty.published payload is not an object")
		}
		if !ids.ValidULID(p.BountyID) || (p.Mode != "human" && p.Mode != "ai") {
			return malformed("bounty.published payload fails the schema")
		}
		if p.Mode != "ai" {
			return nil
		}
		task = outbox.Event{EventType: eventVerifyRequest, AggregateID: p.BountyID,
			Payload: verifyRequested{TaskID: a.NewID(), BountyID: p.BountyID}}
	default:
		return nil
	}
	task.Topic, task.AggregateType, task.PartitionKey = topicAITasks, "bounty", task.AggregateID
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}
	w := outbox.Writer{Producer: outbox.ProducerWorker, Clock: a.Clock}
	return db.InTx(ctx, a.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO processed_events (consumer_group, event_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, groupAITaskDispatcher, env.EventID)
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil // already dispatched
		}
		_, err = w.Write(ctx, tx, task)
		return err
	})
}

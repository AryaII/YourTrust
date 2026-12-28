package main

// Agent D (owner decision 2026-12-22, pulled forward from M5): the ai-task-dispatcher consumer group of
// events/topics.yaml. It turns bounty.submitted into ai.precheck_requested and bounty.published (mode=ai) into
// ai.verify_requested. Registered from init.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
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
	log := d.Log.With("job", groupAITaskDispatcher)
	disp := &aiDispatcher{Pool: d.Pool, Clock: clock.Real{}, NewID: ids.NewULID, Log: log}
	c := &kafka.Consumer{Group: groupAITaskDispatcher, Fetcher: f, Handle: disp.Handle, Log: log, DLQ: d.DLQ}
	return c.Run(ctx)
}

// aiDispatcher is the handler of group ai-task-dispatcher.
//
//   - bounty.submitted → one ai.precheck_requested (round = the submission's seq);
//   - bounty.published with mode=ai → one ai.verify_requested with attempt=1 (FR-BT-11), written by verifyTasks
//     (ai_verify_task.go); attempts 2 and 3 are the ai-result-handler's, with B7 (CI-D-016 (1)): its hook
//     verifyTasks.NextVerify exists but is NOT wired until a1's NextVerifyAttempt is on main, so until then an AI
//     bounty returned by the pre-check (B7) gets no next attempt and is refunded at its deadline (B6);
//   - everything else (mode=human, other bounty events) → nothing.
//
// The task is an outbox row with a new task_id, written in the same transaction as the processed_events row of the
// source event_id: a redelivered or replayed source event writes nothing, and the relay publishes the task like any
// other row, so a Kafka outage between this group and ai.tasks loses nothing either.
//
// A pre-check task is also recorded on its submission (bounty.RecordPrecheckTask, docs/contract-issues.md CI-A-013
// (1)) in that same transaction, so the ai.task_failed of the task, which carries only the task_id, finds its
// submission (B9b, E54). If the submission takes no task (it already has a task or a pre-check outcome, for example
// the pre-check timeout scan skipped it while this group lagged, or it does not exist), no task is written: a task
// nobody can trace would only spend model budget on a result the bounty module ignores. The source event still
// counts as processed.
//
// A verify task is recorded on its bounty the same way (bounty.RecordVerifyTask, CI-A-028 (1)): the server applies
// only the result or failure of the task recorded last. A bounty that takes no task (not open or in_progress any
// more, for example refunded at its deadline while this group lagged, or unknown) gets no ai.verify_requested.
//
// round is copied from the event's seq: the n-th submission of this taker on the bounty (CI-A-013 (2)); the
// dispatcher does not interpret it.
type aiDispatcher struct {
	Pool  db.Beginner
	Clock clock.Clock
	NewID func() string
	Log   *slog.Logger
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
		task = outbox.Event{EventType: eventVerifyRequest, AggregateID: p.BountyID}
	default:
		return nil
	}
	task.Topic, task.AggregateType, task.PartitionKey = topicAITasks, "bounty", task.AggregateID
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}
	w := outbox.Writer{Producer: outbox.ProducerWorker, Clock: a.Clock}
	notRecorded := false
	err := db.InTx(ctx, a.Pool, func(tx pgx.Tx) error {
		notRecorded = false // set only by this run of the function (db.InTx does not retry today; keep it safe if it does)
		tag, err := tx.Exec(ctx, `INSERT INTO processed_events (consumer_group, event_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, groupAITaskDispatcher, env.EventID)
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil // already dispatched
		}
		if task.EventType == eventVerifyRequest {
			vt := verifyTasks{Clock: a.Clock, NewID: a.NewID}
			_, recorded, err := vt.write(ctx, tx, task.AggregateID, 1, nil)
			notRecorded = err == nil && !recorded
			return err
		}
		p := task.Payload.(precheckRequested)
		recorded, err := bounty.RecordPrecheckTask(ctx, tx, p.SubmissionID, p.TaskID, a.Clock.Now())
		if err != nil {
			return err
		}
		if !recorded {
			notRecorded = true
			return nil
		}
		_, err = w.Write(ctx, tx, task)
		return err
	})
	if err == nil && notRecorded {
		a.logNotRecorded(ctx, task) // after the commit: once per committed decision
	}
	return err
}

// logNotRecorded logs, by ids only, a source event whose submission or bounty took no task.
func (a *aiDispatcher) logNotRecorded(ctx context.Context, task outbox.Event) {
	if a.Log == nil {
		return
	}
	if p, ok := task.Payload.(precheckRequested); ok {
		a.Log.WarnContext(ctx, "precheck task not dispatched: the submission has a task or an outcome already, or is unknown",
			"bounty_id", p.BountyID, "submission_id", p.SubmissionID, "round", p.Round)
		return
	}
	a.Log.WarnContext(ctx, "verify task not dispatched: the bounty is not an AI bounty in open or in_progress, or is unknown",
		"bounty_id", task.AggregateID, "attempt", 1)
}

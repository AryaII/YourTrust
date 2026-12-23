package main

// The ai-result-handler consumer group of events/topics.yaml (topic ai.results). Agent B (a2) built it for the AI
// summary (FR-PL-3, CI-D-001 (5)); the other results (ai.precheck_completed: FR-BT-5, agent A; verify and screen:
// later batches) are added to routes / failedRoutes of this one job. A group must have one reader per
// process: a second job reading the same group would split the partitions and each would skip the other's events.
//
// An event type (or a failed task) with no route yet is logged at WARN and committed: there is no DLQ before M5
// (CI-D-002 (8)), and holding the partition would also hold every summary behind it. CI-B-013 records that the
// pre-check routes must exist before pre-check results reach a deployed worker.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
)

// Names from events/topics.yaml and events/schemas/domain-events.v1.json.
const (
	groupAIResultHandler = "ai-result-handler"
	topicAIResults       = "ai.results"
	eventTaskFailed      = "ai.task_failed"
)

func init() {
	register(Job{Name: groupAIResultHandler, Run: runAIResults})
}

func runAIResults(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicAIResults), n.Group(groupAIResultHandler))
	defer func() { _ = f.Close() }()
	log := d.Log.With("job", groupAIResultHandler)
	h := &aiResults{Log: log, Summaries: &claim.SummaryResults{Pool: d.Pool, Redis: rdb, NS: n, Clock: clock.Real{}}}
	c := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: f, Handle: h.Handle, Log: log}
	return c.Run(ctx)
}

// summaryApplier is what the job needs from claim.SummaryResults (a fake in unit tests).
type summaryApplier interface {
	Completed(ctx context.Context, p claim.SummaryCompleted) (string, error)
	Failed(ctx context.Context, taskID, errorCode string, retryable bool) (string, error)
}

// aiResults is the handler of group ai-result-handler.
type aiResults struct {
	Log       *slog.Logger
	Summaries summaryApplier
}

// taskFailed is the ai.task_failed payload.
type taskFailed struct {
	TaskID    string `json:"task_id"`
	Task      string `json:"task"`
	ErrorCode string `json:"error_code"`
	Retryable bool   `json:"retryable"`
}

// routes: event_type → apply. ai.task_failed is routed by its task through failedRoutes.
func (a *aiResults) routes() map[string]func(context.Context, json.RawMessage) (string, error) {
	return map[string]func(context.Context, json.RawMessage) (string, error){
		claim.EventSummaryCompleted: a.summaryCompleted,
	}
}

// failedRoutes: ai.task_failed task → apply.
func (a *aiResults) failedRoutes() map[string]func(context.Context, taskFailed) (string, error) {
	return map[string]func(context.Context, taskFailed) (string, error){
		"summary": func(ctx context.Context, p taskFailed) (string, error) {
			return a.Summaries.Failed(ctx, p.TaskID, p.ErrorCode, p.Retryable)
		},
	}
}

func (a *aiResults) summaryCompleted(ctx context.Context, raw json.RawMessage) (string, error) {
	var p claim.SummaryCompleted
	if err := strictJSON(raw, &p); err != nil {
		return "", malformedResult("ai.summary_completed payload is not its schema")
	}
	return a.Summaries.Completed(ctx, p)
}

func malformedResult(what string) error {
	return kafka.Permanent(errors.New("malformed ai result: " + what))
}

// strictJSON decodes an object with no unknown fields (the payload schemas say additionalProperties: false).
func strictJSON(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Handle implements kafka.Handler. Idempotency: every apply is keyed by task_id (only the first terminal result of a
// task counts, CI-D-001 (5)), so a redelivered or replayed message changes nothing. The summary's state lives in
// Redis, so processed_events (PostgreSQL) could not be written in the same transaction as the effect anyway.
func (a *aiResults) Handle(ctx context.Context, r kafka.Record) error {
	var env envelopeIn
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return malformedResult("envelope is not JSON")
	}
	if env.EventType == "" {
		return malformedResult("envelope without event_type")
	}
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}
	var (
		res  string
		err  error
		task string
	)
	if env.EventType == eventTaskFailed {
		var p taskFailed
		if env.Version != 1 || strictJSON(env.Payload, &p) != nil {
			return malformedResult("ai.task_failed payload is not its schema")
		}
		task = p.Task
		apply, ok := a.failedRoutes()[p.Task]
		if !ok {
			a.Log.WarnContext(ctx, "ai result without a handler yet, skipped", "event_type", env.EventType, "task", p.Task)
			return nil
		}
		res, err = apply(ctx, p)
	} else {
		apply, ok := a.routes()[env.EventType]
		if !ok {
			a.Log.WarnContext(ctx, "ai result without a handler yet, skipped", "event_type", env.EventType)
			return nil
		}
		// events/README.md rule 5: a new event_version needs code here first.
		if env.Version != 1 {
			return malformedResult("unsupported event_version")
		}
		res, err = apply(ctx, env.Payload)
	}
	switch {
	case errors.Is(err, claim.ErrInvalidResult):
		return kafka.Permanent(err)
	case errors.Is(err, claim.ErrSummaryStore):
		// Weakly consistent (architecture §2): skip rather than hold the partition; the summary is asked for again.
		a.Log.WarnContext(ctx, "ai summary result not stored", "event_type", env.EventType, "err", err.Error())
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", env.EventType, err) // PostgreSQL: retried by the consumer
	}
	a.Log.InfoContext(ctx, "ai result applied", "event_type", env.EventType, "task", task, "outcome", res)
	return nil
}

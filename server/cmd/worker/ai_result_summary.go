package main

// Agent B (a2): the summary part of the ai-result-handler job (FR-PL-3, CI-D-001 (5), CI-B-013 (4)). aiResultHandler
// (agent A, ai_result_job.go) is the one reader of ai.results; it applies the pre-check results itself and passes
// every other result here. This handler applies ai.summary_completed and the ai.task_failed of a summary task; a
// result type nobody handles yet (verify, screen) is logged at WARN and committed: there is no DLQ before M5
// (CI-D-002 (8)), and holding the partition would also hold every result behind it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// summaryApplier is what the job needs from claim.SummaryResults (a fake in unit tests).
type summaryApplier interface {
	Completed(ctx context.Context, tx pgx.Tx, p claim.SummaryCompleted) (string, error)
	Failed(ctx context.Context, tx pgx.Tx, taskID, errorCode string) (string, error)
}

// onceTx runs fn on a transaction that also records eventID as processed by this group (AGENTS.md §8). dup is true,
// and fn is not called, when the event was processed before. A fake in unit tests.
type onceTx interface {
	Once(ctx context.Context, eventID uuid.UUID, fn func(tx pgx.Tx) error) (dup bool, err error)
}

// processedTx is onceTx on PostgreSQL: the processed_events row and the effect commit together or not at all.
type processedTx struct{ Pool db.Beginner }

func (p processedTx) Once(ctx context.Context, eventID uuid.UUID, fn func(tx pgx.Tx) error) (dup bool, err error) {
	err = db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO processed_events (consumer_group, event_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, groupAIResultHandler, eventID)
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if tag.RowsAffected() == 0 {
			dup = true
			return nil
		}
		return fn(tx)
	})
	return dup, err
}

// aiSummaryHandler is the summary part of group ai-result-handler.
type aiSummaryHandler struct {
	Log       *slog.Logger
	Summaries summaryApplier
	Tx        onceTx
}

// Required keys of the payloads (the schemas' required lists; additionalProperties: false is checked by strictDecode).
var (
	summaryCompletedKeys = []string{"task_id", "claim_id", "evidence_hash", "summary", "model", "tokens_in", "tokens_out"}
	summaryFailedKeys    = []string{"task_id", "task", "error_code", "retryable"}
)

// hasKeys reports whether raw is an object with every key (a missing key would decode to a zero value: an empty
// summary served as 200, or retryable=false).
func hasKeys(raw json.RawMessage, keys []string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for _, k := range keys {
		if v, ok := m[k]; !ok || string(v) == "null" {
			return false
		}
	}
	return true
}

// optionalNotNull reports whether the optional key of the object raw is absent or not null (references is an array in
// the schema; null would decode to "no references" and hide a broken producer). Items missing n or evidence_id decode
// to 0 and "", which claim.SummaryCompleted.Validate refuses.
func optionalNotNull(raw json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	v, ok := m[key]
	return !ok || string(v) != "null"
}

// summaryFailed is the ai.task_failed payload as this handler reads it. retryable is checked against the schema but
// not stored: the wait before the same evidence is asked for again follows error_code (claim.failureWait).
type summaryFailed struct {
	TaskID    string `json:"task_id"`
	Task      string `json:"task"`
	ErrorCode string `json:"error_code"`
	Retryable bool   `json:"retryable"`
}

// parse validates env and returns the apply function for it; nil apply (and nil error) means no handler yet.
func (a *aiSummaryHandler) parse(env resultEnvelope) (apply func(context.Context, pgx.Tx) (string, error), task string, err error) {
	switch env.EventType {
	case eventTaskFailed:
		var p summaryFailed
		if env.Version != 1 || strictDecode(env.Payload, &p) != nil || !hasKeys(env.Payload, summaryFailedKeys) {
			return nil, "", badResult("ai.task_failed payload is not its schema")
		}
		if p.Task != "summary" {
			return nil, p.Task, nil
		}
		if err := claim.ValidateFailure(p.TaskID, p.ErrorCode); err != nil {
			return nil, "", kafka.Permanent(err)
		}
		return func(ctx context.Context, tx pgx.Tx) (string, error) {
			return a.Summaries.Failed(ctx, tx, p.TaskID, p.ErrorCode)
		}, p.Task, nil
	case claim.EventSummaryCompleted:
		// events/README.md rule 5: a new event_version needs code here first.
		if env.Version != 1 {
			return nil, "", badResult("unsupported event_version")
		}
		var p claim.SummaryCompleted
		if err := strictDecode(env.Payload, &p); err != nil || !hasKeys(env.Payload, summaryCompletedKeys) ||
			!optionalNotNull(env.Payload, "references") {
			return nil, "", badResult("ai.summary_completed payload is not its schema")
		}
		if err := p.Validate(); err != nil {
			return nil, "", kafka.Permanent(err)
		}
		return func(ctx context.Context, tx pgx.Tx) (string, error) {
			return a.Summaries.Completed(ctx, tx, p)
		}, "summary", nil
	}
	return nil, "", nil
}

// Handle applies one result that aiResultHandler did not take, on one transaction with its processed_events row: a
// redelivered event_id writes nothing (CI-D-001 (5)), and the task state in ai_summary_tasks makes a second terminal
// result of the same task_id with another event_id change nothing either. A database error is returned, so the
// consumer retries without committing the offset.
func (a *aiSummaryHandler) Handle(ctx context.Context, env resultEnvelope) error {
	apply, task, err := a.parse(env)
	if err != nil {
		return err
	}
	if apply == nil {
		a.Log.WarnContext(ctx, "ai result without a handler yet, skipped", "event_type", env.EventType, "task", task)
		return nil
	}
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}
	var res string
	dup, err := a.Tx.Once(ctx, env.EventID, func(tx pgx.Tx) error {
		var err error
		res, err = apply(ctx, tx)
		return err
	})
	switch {
	case errors.Is(err, claim.ErrInvalidResult):
		return kafka.Permanent(err)
	case err != nil:
		return fmt.Errorf("%s: %w", env.EventType, err)
	case dup:
		a.Log.InfoContext(ctx, "ai result already applied, skipped", "event_type", env.EventType, "task", task)
		return nil
	}
	a.Log.InfoContext(ctx, "ai result applied", "event_type", env.EventType, "task", task, "outcome", res)
	return nil
}

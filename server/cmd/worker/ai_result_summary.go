package main

// Agent B (a2): the summary part of the ai-result-handler job (FR-PL-3, CI-D-001 (5)). aiResultHandler (agent A,
// ai_result_job.go) is the one reader of ai.results; it applies the pre-check results itself and passes every other
// result here. This handler applies ai.summary_completed and the ai.task_failed of a summary task; a result type
// nobody handles yet (verify, screen) is logged at WARN and committed: there is no DLQ before M5 (CI-D-002 (8)), and
// holding the partition would also hold every result behind it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// summaryApplier is what the job needs from claim.SummaryResults (a fake in unit tests).
type summaryApplier interface {
	Completed(ctx context.Context, p claim.SummaryCompleted) (string, error)
	Failed(ctx context.Context, taskID, errorCode string, retryable bool) (string, error)
}

// eventMarks remembers which event_ids this group has applied (CI-D-001 (5): Go dedupes by event_id). nil = none.
type eventMarks interface {
	Seen(ctx context.Context, id uuid.UUID) (bool, error)
	Mark(ctx context.Context, id uuid.UUID) error
}

// seenTTL keeps a mark longer than the topic's retention (168 h, events/topics.yaml), so a redelivery or a replay
// from the topic is always recognised; ±10% jitter (conventions §9).
const seenTTL = 8 * 24 * time.Hour

// redisMarks stores the marks in Redis (yt:ai:result:seen:<event_id>). The effect of a summary result is in Redis too,
// so processed_events (PostgreSQL) could not share a transaction with it (CI-B-013). A mark is written after the
// effect: a crash between the two applies the event again, which the task state makes harmless.
type redisMarks struct {
	rdb *goredis.Client
	ns  ns.NS
}

func (m redisMarks) key(id uuid.UUID) string {
	return m.ns.RedisKey("ai", "result", "seen", id.String())
}

func (m redisMarks) Seen(ctx context.Context, id uuid.UUID) (bool, error) {
	n, err := m.rdb.Exists(ctx, m.key(id)).Result()
	return n > 0, err
}

func (m redisMarks) Mark(ctx context.Context, id uuid.UUID) error {
	ttl := seenTTL + time.Duration(rand.Int64N(int64(seenTTL/5))) - seenTTL/10 //nolint:gosec // TTL jitter, not security
	return m.rdb.Set(ctx, m.key(id), 1, ttl).Err()
}

// aiSummaryHandler is the summary part of group ai-result-handler.
type aiSummaryHandler struct {
	Log       *slog.Logger
	Summaries summaryApplier
	Seen      eventMarks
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

// summaryFailed is the ai.task_failed payload as this handler reads it.
type summaryFailed struct {
	TaskID    string `json:"task_id"`
	Task      string `json:"task"`
	ErrorCode string `json:"error_code"`
	Retryable bool   `json:"retryable"`
}

// routes: event_type → apply. ai.task_failed is routed by its task through failedRoutes.
func (a *aiSummaryHandler) routes() map[string]func(context.Context, json.RawMessage) (string, error) {
	return map[string]func(context.Context, json.RawMessage) (string, error){
		claim.EventSummaryCompleted: a.summaryCompleted,
	}
}

// failedRoutes: ai.task_failed task → apply.
func (a *aiSummaryHandler) failedRoutes() map[string]func(context.Context, summaryFailed) (string, error) {
	return map[string]func(context.Context, summaryFailed) (string, error){
		"summary": func(ctx context.Context, p summaryFailed) (string, error) {
			return a.Summaries.Failed(ctx, p.TaskID, p.ErrorCode, p.Retryable)
		},
	}
}

func (a *aiSummaryHandler) summaryCompleted(ctx context.Context, raw json.RawMessage) (string, error) {
	var p claim.SummaryCompleted
	if err := strictDecode(raw, &p); err != nil || !hasKeys(raw, summaryCompletedKeys) {
		return "", badResult("ai.summary_completed payload is not its schema")
	}
	return a.Summaries.Completed(ctx, p)
}

// Handle applies one result that aiResultHandler did not take. Idempotency has two layers (CI-D-001 (5)): an
// event_id applied before is skipped (Seen), and every apply is keyed by task_id (only the first terminal result of a
// task counts), so even an event whose mark was lost changes nothing the second time. A Redis error on the mark is
// not fatal: the task state still holds.
func (a *aiSummaryHandler) Handle(ctx context.Context, env resultEnvelope) error {
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}
	if a.Seen != nil {
		seen, err := a.Seen.Seen(ctx, env.EventID)
		if err != nil {
			a.Log.WarnContext(ctx, "ai result: event_id mark unavailable, relying on the task state", "err", err.Error())
		} else if seen {
			a.Log.InfoContext(ctx, "ai result already applied, skipped", "event_type", env.EventType)
			return nil
		}
	}
	var (
		res  string
		err  error
		task string
	)
	if env.EventType == eventTaskFailed {
		var p summaryFailed
		if env.Version != 1 || strictDecode(env.Payload, &p) != nil || !hasKeys(env.Payload, summaryFailedKeys) {
			return badResult("ai.task_failed payload is not its schema")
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
			return badResult("unsupported event_version")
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
	if a.Seen != nil {
		if err := a.Seen.Mark(ctx, env.EventID); err != nil {
			a.Log.WarnContext(ctx, "ai result: event_id mark not written", "err", err.Error())
		}
	}
	return nil
}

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
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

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
	h := &aiResults{Log: log, Summaries: &claim.SummaryResults{Pool: d.Pool, Redis: rdb, NS: n, Clock: clock.Real{}},
		Seen: redisMarks{rdb: rdb, ns: n}}
	c := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: f, Handle: h.Handle, Log: log}
	return c.Run(ctx)
}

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
	ttl := seenTTL + time.Duration(rand.Int64N(int64(seenTTL/5))) - seenTTL/10
	return m.rdb.Set(ctx, m.key(id), 1, ttl).Err()
}

// aiResults is the handler of group ai-result-handler.
type aiResults struct {
	Log       *slog.Logger
	Summaries summaryApplier
	Seen      eventMarks
}

// Required keys of the payloads (the schemas' required lists; additionalProperties: false is checked by strictJSON).
var (
	summaryCompletedKeys = []string{"task_id", "claim_id", "evidence_hash", "summary", "model", "tokens_in", "tokens_out"}
	taskFailedKeys       = []string{"task_id", "task", "error_code", "retryable"}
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
	if err := strictJSON(raw, &p); err != nil || !hasKeys(raw, summaryCompletedKeys) {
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

// Handle implements kafka.Handler. Idempotency has two layers (CI-D-001 (5)): an event_id applied before is skipped
// (Seen), and every apply is keyed by task_id (only the first terminal result of a task counts), so even an event
// whose mark was lost changes nothing the second time. A Redis error on the mark is not fatal: the task state still
// holds.
func (a *aiResults) Handle(ctx context.Context, r kafka.Record) error {
	var env envelopeIn
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return malformedResult("envelope is not JSON")
	}
	if env.EventType == "" || env.EventID == uuid.Nil {
		return malformedResult("envelope without event_type or event_id")
	}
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
		var p taskFailed
		if env.Version != 1 || strictJSON(env.Payload, &p) != nil || !hasKeys(env.Payload, taskFailedKeys) {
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
	if a.Seen != nil {
		if err := a.Seen.Mark(ctx, env.EventID); err != nil {
			a.Log.WarnContext(ctx, "ai result: event_id mark not written", "err", err.Error())
		}
	}
	return nil
}

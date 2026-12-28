package main

// Agent A: the ai-result-handler consumer group of events/topics.yaml, pre-check part (FR-BT-5). It applies
// ai.precheck_completed (B7, B8, B8b, B9) and the ai.task_failed of a pre-check task (B9b, E54) to the bounty state
// machine. After B7 on a mode=ai bounty it calls the NextVerify hook on the same transaction, so the verifier's next
// attempt is requested with B7 or not at all (CI-D-016 (1); the hook, verifyTasks.NextVerify, is agent D's and is not
// wired in runAIResultHandler yet). Agent B (a2) added the summary results (FR-PL-3) as a second handler of this one
// job (aiSummaryHandler, ai_result_summary.go): a consumer group has one reader, so every result type of the topic is
// routed from here by its event type (and ai.task_failed by its task). Agent D (a3) added the verify results
// (FR-BT-11) as a third handler (aiVerifyHandler, ai_result_verify.go). Screen results have no handler yet: they are
// logged and skipped, with no processed_events row, so the handler that adds them later still sees a replay.
// Registered from init.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// Names from events/topics.yaml and events/schemas/domain-events.v1.json.
const (
	groupAIResultHandler  = "ai-result-handler"
	topicAIResults        = "ai.results"
	eventPrecheckComplete = "ai.precheck_completed"
	eventTaskFailed       = "ai.task_failed"
	taskPrecheck          = "precheck"
)

// Limits of the ai.precheck_completed payload schema.
const (
	maxPrecheckReasons   = 10
	maxPrecheckReasonLen = 300
	maxPrecheckModelLen  = 64
	maxTaskErrorCodeLen  = 64
)

func init() {
	register(Job{Name: groupAIResultHandler, Run: runAIResultHandler})
}

func runAIResultHandler(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicAIResults), n.Group(groupAIResultHandler))
	defer func() { _ = f.Close() }()
	log := d.Log.With("job", groupAIResultHandler)
	clk := clock.Real{}
	svc := bounty.NewService(bounty.Deps{Pool: d.Pool, Clock: clk})
	h := &aiResultHandler{Pool: d.Pool, Svc: svc, Clock: clk, Log: log,
		Summaries: &aiSummaryHandler{Log: log, Summaries: &claim.SummaryResults{Clock: clk}, Tx: processedTx{Pool: d.Pool}},
		Verify:    &aiVerifyHandler{Svc: svc, Tx: processedTx{Pool: d.Pool}, Clock: clk, AIUserID: adapters.AIUserID, Log: log}}
	c := &kafka.Consumer{Group: groupAIResultHandler, Fetcher: f, Handle: h.Handle, Log: log, DLQ: d.DLQ}
	return c.Run(ctx)
}

// aiResultHandler is the handler of group ai-result-handler: pre-check results here, summary results in Summaries.
//
// One transaction per event: the processed_events row of its event_id, the bounty transition with its event row and
// outbox row, and the outcome on the submission, all or nothing (AGENTS.md §8). A redelivered event (same event_id;
// ai-service derives it from the task_id, CI-D-001 (5)) writes nothing. A second final result of the same submission
// with another event_id (for example a pass after the task was already given up) is ignored by the bounty module.
type aiResultHandler struct {
	Pool  db.Beginner
	Svc   *bounty.Service
	Clock clock.Clock
	Log   *slog.Logger
	// Summaries handles ai.summary_completed and the ai.task_failed of a summary task, and logs and skips the result
	// types nobody handles yet (verify, screen). nil: those events are skipped without a log line.
	Summaries *aiSummaryHandler
	// Verify handles ai.verify_completed and the ai.task_failed of a verify task (FR-BT-11). nil: they go to
	// Summaries, which logs and skips them.
	Verify *aiVerifyHandler
	// NextVerify requests the verifier's next attempt after a pre-check returned an AI bounty's submission (B7,
	// CI-D-016 (1)): it writes ai.verify_requested (attempt, feedback = the pre-check's reasons) to the outbox and
	// records the task on the bounty (bounty.RecordVerifyTask), on tx, the transaction that applies B7. An error rolls
	// back B7 with it, so B7 and the next request commit together or not at all. Agent D (a3) implements it
	// (verifyTasks.NextVerify, ai_verify_task.go) and wires it in runAIResultHandler. nil: B7 commits alone and the
	// skip is logged.
	NextVerify NextVerifyFunc
}

// NextVerifyFunc is the hook of aiResultHandler.NextVerify. feedback may quote submission text: never log it.
type NextVerifyFunc func(ctx context.Context, tx pgx.Tx, bountyID string, attempt int, feedback []string) error

// resultEnvelope is the part of the domain envelope (events/schemas/envelope.v1.json) the handler reads.
type resultEnvelope struct {
	EventID   uuid.UUID       `json:"event_id"`
	EventType string          `json:"event_type"`
	Version   int             `json:"event_version"`
	RequestID *string         `json:"request_id"`
	Payload   json.RawMessage `json:"payload"`
}

// precheckCompleted is the ai.precheck_completed payload; pointers tell a missing field from a zero value.
type precheckCompleted struct {
	TaskID       *string   `json:"task_id"`
	BountyID     *string   `json:"bounty_id"`
	SubmissionID *string   `json:"submission_id"`
	Round        *int      `json:"round"`
	Result       *string   `json:"result"`
	Reasons      *[]string `json:"reasons"`
	Model        *string   `json:"model"`
	TokensIn     *int64    `json:"tokens_in"`
	TokensOut    *int64    `json:"tokens_out"`
	LatencyMs    *int64    `json:"latency_ms"`
}

// taskFailed is the ai.task_failed payload.
type taskFailed struct {
	TaskID    *string `json:"task_id"`
	Task      *string `json:"task"`
	ErrorCode *string `json:"error_code"`
	Retryable *bool   `json:"retryable"`
}

var errBadResult = errors.New("malformed ai result")

func badResult(what string) error { return kafka.Permanent(fmt.Errorf("%w: %s", errBadResult, what)) }

// strictDecode decodes raw into v and refuses unknown fields (the payload schemas have additionalProperties: false).
func strictDecode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// parsePrecheckCompleted validates the payload against the schema of ai.precheck_completed.
func parsePrecheckCompleted(raw json.RawMessage) (bounty.PrecheckResult, error) {
	var p precheckCompleted
	if err := strictDecode(raw, &p); err != nil {
		return bounty.PrecheckResult{}, badResult("ai.precheck_completed payload is not the schema's object")
	}
	if p.TaskID == nil || p.BountyID == nil || p.SubmissionID == nil || p.Round == nil || p.Result == nil ||
		p.Reasons == nil || p.Model == nil || p.TokensIn == nil || p.TokensOut == nil || p.LatencyMs == nil {
		return bounty.PrecheckResult{}, badResult("ai.precheck_completed payload misses a required field")
	}
	ok := ids.ValidULID(*p.TaskID) && ids.ValidULID(*p.BountyID) && ids.ValidULID(*p.SubmissionID) &&
		*p.Round >= 1 && *p.Round <= 3 && (*p.Result == "pass" || *p.Result == "fail") &&
		len(*p.Reasons) <= maxPrecheckReasons && utf8.RuneCountInString(*p.Model) <= maxPrecheckModelLen &&
		*p.TokensIn >= 0 && *p.TokensOut >= 0 && *p.LatencyMs >= 0
	for _, r := range *p.Reasons {
		ok = ok && utf8.RuneCountInString(r) <= maxPrecheckReasonLen
	}
	if !ok {
		return bounty.PrecheckResult{}, badResult("ai.precheck_completed payload fails the schema")
	}
	return bounty.PrecheckResult{
		TaskID: *p.TaskID, BountyID: *p.BountyID, SubmissionID: *p.SubmissionID, Round: *p.Round,
		Pass: *p.Result == "pass", Reasons: *p.Reasons, Model: *p.Model,
		TokensIn: *p.TokensIn, TokensOut: *p.TokensOut, LatencyMs: *p.LatencyMs,
	}, nil
}

// parseTaskFailed validates the payload of ai.task_failed; mine is false for a task this handler does not apply.
func parseTaskFailed(raw json.RawMessage) (f bounty.PrecheckFailure, mine bool, err error) {
	var p taskFailed
	if err := strictDecode(raw, &p); err != nil {
		return bounty.PrecheckFailure{}, false, badResult("ai.task_failed payload is not the schema's object")
	}
	if p.TaskID == nil || p.Task == nil || p.ErrorCode == nil || p.Retryable == nil {
		return bounty.PrecheckFailure{}, false, badResult("ai.task_failed payload misses a required field")
	}
	switch *p.Task {
	case taskPrecheck:
	case "summary", "verify", "screen":
		return bounty.PrecheckFailure{}, false, nil
	default:
		return bounty.PrecheckFailure{}, false, badResult("ai.task_failed task is not in the schema's enum")
	}
	if !ids.ValidULID(*p.TaskID) || utf8.RuneCountInString(*p.ErrorCode) > maxTaskErrorCodeLen {
		return bounty.PrecheckFailure{}, false, badResult("ai.task_failed payload fails the schema")
	}
	return bounty.PrecheckFailure{TaskID: *p.TaskID, ErrorCode: *p.ErrorCode, Retryable: *p.Retryable}, true, nil
}

// Handle implements kafka.Handler.
func (h *aiResultHandler) Handle(ctx context.Context, r kafka.Record) error {
	var env resultEnvelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return badResult("envelope is not JSON")
	}
	if env.EventID == uuid.Nil || env.EventType == "" {
		return badResult("envelope without event_id or event_type")
	}
	var (
		apply    func(ctx context.Context, tx pgx.Tx, tm bounty.Timing) (bounty.PrecheckApplied, error)
		now      time.Time // set below, once the event is known to be this handler's
		feedback []string  // the pre-check's reasons, for the next verify attempt
	)
	switch env.EventType {
	case eventPrecheckComplete:
		if env.Version != 1 { // events/README.md rule 5: a new version needs code here first
			return badResult("unsupported event_version")
		}
		res, err := parsePrecheckCompleted(env.Payload)
		if err != nil {
			return err
		}
		feedback = res.Reasons
		apply = func(ctx context.Context, tx pgx.Tx, tm bounty.Timing) (bounty.PrecheckApplied, error) {
			return h.Svc.ApplyPrecheckResult(ctx, tx, tm, res, now)
		}
	case eventTaskFailed:
		if env.Version != 1 {
			return badResult("unsupported event_version")
		}
		f, mine, err := parseTaskFailed(env.Payload)
		if err != nil {
			return err
		}
		if !mine {
			return h.others(ctx, env)
		}
		apply = func(ctx context.Context, tx pgx.Tx, tm bounty.Timing) (bounty.PrecheckApplied, error) {
			return h.Svc.SkipPrecheck(ctx, tx, tm, f, now)
		}
	default:
		return h.others(ctx, env) // summary results; verify and screen are not handled yet
	}
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}

	now = h.Clock.Now()
	tm, err := h.Svc.TimingConfig(ctx) // before the transaction: it may read the pool (AGENTS.md §8)
	if err != nil {
		return err
	}
	var applied bounty.PrecheckApplied
	dup := false
	err = db.InTx(ctx, h.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO processed_events (consumer_group, event_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, groupAIResultHandler, env.EventID)
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if tag.RowsAffected() == 0 {
			dup = true
			return nil
		}
		applied, err = apply(ctx, tx, tm)
		if err != nil || applied.NextVerifyAttempt == 0 {
			return err
		}
		if h.NextVerify == nil {
			h.Log.WarnContext(ctx, "next verify attempt not requested: no hook", "bounty_id", applied.BountyID,
				"attempt", applied.NextVerifyAttempt)
			return nil
		}
		if err := h.NextVerify(ctx, tx, applied.BountyID, applied.NextVerifyAttempt, feedback); err != nil {
			return fmt.Errorf("next verify attempt %d of %s: %w", applied.NextVerifyAttempt, applied.BountyID, err)
		}
		return nil
	})
	if errors.Is(err, bounty.ErrPrecheckMismatch) || errors.Is(err, bounty.ErrPrecheckTaskUnknown) {
		return kafka.Permanent(err) // rolled back; logged and skipped by the consumer
	}
	if err != nil || dup {
		return err
	}
	if applied.Rule == "" {
		h.Log.InfoContext(ctx, "ai precheck result ignored (duplicate or stale)", "event_type", env.EventType,
			"bounty_id", applied.BountyID)
	} else {
		h.Log.InfoContext(ctx, "ai precheck result applied", "event_type", env.EventType, "bounty_id", applied.BountyID,
			"rule", applied.Rule)
	}
	return nil
}

// others passes a result that is not a pre-check's to the verify handler, then to the summary handler, which logs and
// skips what it has no handler for either.
func (h *aiResultHandler) others(ctx context.Context, env resultEnvelope) error {
	if h.Verify != nil {
		if handled, err := h.Verify.Handle(ctx, env); handled {
			return err
		}
	}
	if h.Summaries == nil {
		return nil
	}
	return h.Summaries.Handle(ctx, env)
}

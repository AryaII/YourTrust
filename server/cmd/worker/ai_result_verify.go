package main

// Agent D (a3), FR-BT-11 part 2: the verify part of the ai-result-handler job. aiResultHandler (agent A,
// ai_result_job.go) is the one reader of ai.results; it passes ai.verify_completed and the ai.task_failed of a verify
// task here, and the bounty module applies them (bounty/verify.go, CI-A-028):
//
//   - ai.verify_completed status=ok     → Service.ApplyVerifyResult as UTrust AI (B2+B5, or B5 on a later attempt;
//     evidence that breaks the submission rules is B3b there);
//   - ai.verify_completed status=failed → Service.FailVerifyTask (B3b; process is not stored: there is no submission);
//   - ai.task_failed with task=verify   → Service.FailVerifyTask (B3b).
//
// One transaction per event with its processed_events row (onceTx): a redelivered event_id writes nothing, and the
// bounty module applies only the task recorded on the bounty now, so a result of an older attempt, or the same result
// under another event_id, changes nothing either. This handler checks the payload's shape (an object of the schema's
// keys and types, the required keys, the ids, status, model, the counts); a payload that breaks it is skipped
// (kafka.Permanent: the DLQ, replayable after a fix). The content of evidence and process is the bounty module's to
// judge: what breaks it is B3b there (CI-A-028 (5), CI-A-030 (3)).
// AI output is advice: this handler only passes it on, the bounty module decides (AGENTS.md §8). Evidence bodies and
// URLs are never logged.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

const (
	eventVerifyComplete = "ai.verify_completed"
	taskVerify          = "verify"
)

// Fields of the ai.verify_completed payload schema that this handler checks.
const (
	maxVerifyModelLen  = 64
	verifyStatusOK     = "ok"
	verifyStatusFailed = "failed"
)

// verifyApplier is what the handler needs from *bounty.Service (a fake in unit tests).
type verifyApplier interface {
	VerifyConfig(ctx context.Context) (bounty.VerifyConfig, error)
	ApplyVerifyResult(ctx context.Context, tx pgx.Tx, cfg bounty.VerifyConfig, r bounty.VerifyResult, now time.Time) (bounty.VerifyApplied, error)
	FailVerifyTask(ctx context.Context, tx pgx.Tx, taskID string, now time.Time) (bounty.VerifyApplied, error)
}

// aiVerifyHandler is the verify part of group ai-result-handler.
type aiVerifyHandler struct {
	Svc      verifyApplier
	Tx       onceTx
	Clock    clock.Clock
	AIUserID string // adapters.AIUserID
	Log      *slog.Logger
}

// verifyItemIn is one item of payload.evidence; pointers tell a missing field from an empty one.
type verifyItemIn struct {
	Stance    *string `json:"stance"`
	Body      *string `json:"body"`
	SourceURL *string `json:"source_url"`
}

// verifyCompleted is the ai.verify_completed payload. process stays raw: the bounty module validates and stores it.
type verifyCompleted struct {
	TaskID       *string         `json:"task_id"`
	BountyID     *string         `json:"bounty_id"`
	Status       *string         `json:"status"`
	Evidence     *[]verifyItemIn `json:"evidence"`
	TraceID      *string         `json:"trace_id"`
	Model        *string         `json:"model"`
	TokensIn     *int64          `json:"tokens_in"`
	TokensOut    *int64          `json:"tokens_out"`
	CostMicroCNY *int64          `json:"cost_micro_cny"`
	Process      json.RawMessage `json:"process"`
}

// verifyApply is one parsed verify event, ready to apply.
type verifyApply struct {
	ok     bool // status=ok: ApplyVerifyResult; otherwise FailVerifyTask
	result bounty.VerifyResult
	taskID string
	what   string // for the log: "completed ok", "completed failed", "task_failed"
}

// parseVerifyCompleted checks the payload against the schema of ai.verify_completed.
func parseVerifyCompleted(raw json.RawMessage, aiUserID string) (verifyApply, error) {
	var p verifyCompleted
	if err := strictDecode(raw, &p); err != nil {
		return verifyApply{}, badResult("ai.verify_completed payload is not the schema's object")
	}
	if p.TaskID == nil || p.BountyID == nil || p.Status == nil || p.Evidence == nil || p.TraceID == nil ||
		p.Model == nil || p.TokensIn == nil || p.TokensOut == nil || p.CostMicroCNY == nil {
		return verifyApply{}, badResult("ai.verify_completed payload misses a required field")
	}
	ok := ids.ValidULID(*p.TaskID) && ids.ValidULID(*p.BountyID) && ids.ValidULID(*p.TraceID) &&
		(*p.Status == verifyStatusOK || *p.Status == verifyStatusFailed) &&
		utf8.RuneCountInString(*p.Model) <= maxVerifyModelLen && *p.TokensIn >= 0 && *p.TokensOut >= 0 &&
		*p.CostMicroCNY >= 0
	if !ok {
		return verifyApply{}, badResult("ai.verify_completed payload fails the schema")
	}
	if *p.Status == verifyStatusFailed {
		return verifyApply{taskID: *p.TaskID, what: "completed failed"}, nil
	}
	// The evidence and the process are not judged here: their count, lengths, stance, a missing field (passed on as
	// "") and the process's own schema are the bounty module's, which refunds a result that breaks them (B3b,
	// CI-A-028 (5), CI-A-030 (3)) instead of leaving the reward frozen until the deadline.
	evidence := make([]bounty.VerifyEvidence, len(*p.Evidence))
	for i, it := range *p.Evidence {
		evidence[i] = bounty.VerifyEvidence{Stance: deref(it.Stance), Body: deref(it.Body), SourceURL: deref(it.SourceURL)}
	}
	return verifyApply{ok: true, taskID: *p.TaskID, what: "completed ok", result: bounty.VerifyResult{
		TaskID: *p.TaskID, BountyID: *p.BountyID, AIUserID: aiUserID, Evidence: evidence, Process: p.Process}}, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// taskOf reads payload.task of an ai.task_failed; "" when it has none (the full check is the handler's that owns it).
func taskOf(raw json.RawMessage) string {
	var p struct {
		Task string `json:"task"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Task
}

// parseVerifyFailed checks an ai.task_failed of a verify task against its schema.
func parseVerifyFailed(raw json.RawMessage) (verifyApply, error) {
	var p taskFailed
	if err := strictDecode(raw, &p); err != nil {
		return verifyApply{}, badResult("ai.task_failed payload is not the schema's object")
	}
	if p.TaskID == nil || p.Task == nil || p.ErrorCode == nil || p.Retryable == nil {
		return verifyApply{}, badResult("ai.task_failed payload misses a required field")
	}
	if *p.Task != taskVerify || !ids.ValidULID(*p.TaskID) || utf8.RuneCountInString(*p.ErrorCode) > maxTaskErrorCodeLen {
		return verifyApply{}, badResult("ai.task_failed payload fails the schema")
	}
	return verifyApply{taskID: *p.TaskID, what: "task_failed " + *p.ErrorCode}, nil
}

// Handle applies env when it is a verify result; handled is false, and nothing is done, for any other event.
func (v *aiVerifyHandler) Handle(ctx context.Context, env resultEnvelope) (handled bool, err error) {
	var a verifyApply
	switch {
	case env.EventType == eventVerifyComplete:
		if env.Version != 1 { // events/README.md rule 5: a new version needs code here first
			return true, badResult("unsupported event_version")
		}
		a, err = parseVerifyCompleted(env.Payload, v.AIUserID)
	case env.EventType == eventTaskFailed && taskOf(env.Payload) == taskVerify:
		if env.Version != 1 {
			return true, badResult("unsupported event_version")
		}
		a, err = parseVerifyFailed(env.Payload)
	default:
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if env.RequestID != nil && *env.RequestID != "" {
		ctx = logging.WithRequestID(ctx, *env.RequestID)
	}

	var cfg bounty.VerifyConfig
	if a.ok {
		if cfg, err = v.Svc.VerifyConfig(ctx); err != nil { // before the transaction: it may read the pool (AGENTS.md §8)
			return true, err
		}
	}
	now := v.Clock.Now()
	var applied bounty.VerifyApplied
	dup, err := v.Tx.Once(ctx, env.EventID, func(tx pgx.Tx) error {
		var err error
		if a.ok {
			applied, err = v.Svc.ApplyVerifyResult(ctx, tx, cfg, a.result, now)
		} else {
			applied, err = v.Svc.FailVerifyTask(ctx, tx, a.taskID, now)
		}
		return err
	})
	switch {
	case errors.Is(err, bounty.ErrVerifyMismatch) || errors.Is(err, bounty.ErrVerifyInvalid):
		return true, kafka.Permanent(err) // rolled back; logged and skipped by the consumer
	case err != nil:
		return true, fmt.Errorf("%s: %w", env.EventType, err)
	case dup:
		v.Log.InfoContext(ctx, "ai verify result already applied, skipped", "event_type", env.EventType, "task_id", a.taskID)
		return true, nil
	}
	if applied.Rule == "" {
		v.Log.InfoContext(ctx, "ai verify result ignored", "event_type", env.EventType, "what", a.what,
			"task_id", a.taskID, "bounty_id", applied.BountyID, "ignored", applied.Ignored)
	} else {
		v.Log.InfoContext(ctx, "ai verify result applied", "event_type", env.EventType, "what", a.what,
			"task_id", a.taskID, "bounty_id", applied.BountyID, "rule", applied.Rule, "submission_id", applied.SubmissionID)
	}
	return true, nil
}

package bounty

// precheck.go: the Go half of FR-BT-5. The ai-result-handler (cmd/worker) calls these when ai-service answers an
// ai.precheck_requested task. AI output is advice: ai-service only says pass or fail; the state change, the counters
// and the reopen rule are decided here (AGENTS.md §8).
//
//   - ai.precheck_completed pass → B9 (pending_acceptance, due_at = now + acceptance timeout);
//   - fail with fewer than PrecheckReturns earlier failures → B7 (back to in_progress, pre_check_count + 1);
//   - fail after PrecheckReturns earlier failures → B8 (reopened: open, no taker, old taker excluded, deadline
//     unchanged, all submissions kept; E4, E61); on a mode=ai bounty B8b instead (refunded, reason ai_failed,
//     FR-BT-11), and B7 leaves it in_progress and returns NextVerifyAttempt, which the ai-result-handler requests on
//     the same transaction (CI-D-016 (1));
//   - ai.task_failed of a pre-check task → B9b (pending_acceptance with ai_precheck_skipped, E54);
//   - no result within bounty.precheck_timeout_minutes (the worker's timeout scan, ExpirePrechecks) → B9b as well
//     (CI-A-013 (3)).
//
// The task of a submission is bounty_submissions.precheck_task_id (migration 0007), written by the ai-task-dispatcher
// through RecordPrecheckTask; seq counts per taker and B8 resets the counters (CI-A-013 (1)(2)).
//
// Every result applies at most once (docs/contract-issues.md CI-D-001 (5), owner decision 2026-12-22): the first final
// result of a submission is stored in bounty_submissions.precheck_status, and a later one (a duplicate, a DLQ replay,
// a result for an earlier round) is ignored and changes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// PrecheckReturns is how many times a pre-check may send a submission back (B7); the next failure reopens the bounty
// (B8). PRD FR-BT-5 "最多退回 2 次", docs/state-machines.md B7 "pre_check_count < 2 before increment".
const PrecheckReturns = 2

// bounty_submissions.precheck_status values.
const (
	precheckPending = "pending"
	precheckPass    = "pass"
	precheckFail    = "fail"
	precheckSkipped = "skipped"
)

// ErrPrecheckMismatch: a result names a submission that does not exist, belongs to another bounty or has another
// round. It can never apply; the consumer skips it (kafka.Permanent).
var ErrPrecheckMismatch = errors.New("precheck result does not match a submission")

// ErrPrecheckTaskUnknown: ai.task_failed names a task that no submission recorded (RecordPrecheckTask was not called
// at dispatch). It can never apply; the consumer skips it.
var ErrPrecheckTaskUnknown = errors.New("precheck task unknown")

// PrecheckResult is a validated ai.precheck_completed payload.
type PrecheckResult struct {
	TaskID       string
	BountyID     string
	SubmissionID string
	Round        int
	Pass         bool
	Reasons      []string // may quote submission text: plain text, never logged (CI-A-005)
	Model        string
	TokensIn     int64
	TokensOut    int64
	LatencyMs    int64
}

// PrecheckFailure is a validated ai.task_failed payload of a pre-check task.
type PrecheckFailure struct {
	TaskID    string
	ErrorCode string
	Retryable bool
}

// PrecheckApplied says what a result did: the rule id (B7, B8, B8b, B9, B9b), or "" when it was ignored as a
// duplicate or as stale.
type PrecheckApplied struct {
	Rule     string
	BountyID string
	// NextVerifyAttempt is the attempt number of the verifier's next ai.verify_requested when the result put a
	// mode=ai bounty back in in_progress (B7): the incremented pre_check_count + 1, so 2 or 3. 0 otherwise: a human
	// bounty, the third return (B8b), any other rule, or an ignored result. The caller requests that attempt on the
	// same transaction (CI-D-016 (1)).
	NextVerifyAttempt int
}

// storedResult is bounty_submissions.ai_precheck_result after the outcome, written whole by SetPrecheckOutcome; the
// task id is also in the precheck_task_id column when the dispatcher recorded it.
type storedResult struct {
	TaskID    string   `json:"task_id"`
	Result    string   `json:"result"`
	Reasons   []string `json:"reasons"`
	Model     string   `json:"model"`
	TokensIn  int64    `json:"tokens_in"`
	TokensOut int64    `json:"tokens_out"`
	LatencyMs int64    `json:"latency_ms"`
}

// storedFailure is bounty_submissions.ai_precheck_result after B9b.
type storedFailure struct {
	TaskID    string `json:"task_id"`
	Result    string `json:"result"`
	ErrorCode string `json:"error_code"`
	Retryable bool   `json:"retryable"`
}

// ApplyPrecheckResult applies an ai.precheck_completed on tx (B7, B8 or B9). tm must have been read before tx opened
// (TimingConfig). In order:
//
//  1. lock the bounty, then the submission (the lock order of Submit); an unknown bounty or submission, a submission
//     of another bounty or with another seq than r.Round → ErrPrecheckMismatch, nothing written;
//  2. the submission already has an outcome, or another task was recorded for it → ignored (duplicate or replay);
//  3. the bounty is not in ai_precheck or has moved past this submission (another taker, or submission_count ≠ seq)
//     → ignored (stale);
//  4. Apply the rule; store the outcome and the result on the submission.
func (s *Service) ApplyPrecheckResult(ctx context.Context, tx pgx.Tx, tm Timing, r PrecheckResult, now time.Time) (PrecheckApplied, error) {
	b, sub, err := lockPrecheck(ctx, tx, r.BountyID, r.SubmissionID)
	if err != nil {
		return PrecheckApplied{}, err
	}
	if int(sub.Seq) != r.Round {
		return PrecheckApplied{}, fmt.Errorf("%w: round %d, submission seq %d", ErrPrecheckMismatch, r.Round, sub.Seq)
	}
	if !precheckOpen(b, sub, r.TaskID) {
		return PrecheckApplied{BountyID: b.ID}, nil
	}

	trig, outcome := TrigPrecheckPassed, precheckPass
	if !r.Pass {
		outcome = precheckFail
		trig = TrigPrecheckFailed
		if b.PreCheckCount >= PrecheckReturns {
			trig = TrigPrecheckFailedFinal
			if b.Mode == ModeAI { // B8b replaces B8: refunded, reason ai_failed (FR-BT-11)
				trig = TrigAIFailed
			}
		}
	}
	reasons := r.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	stored, err := json.Marshal(storedResult{TaskID: r.TaskID, Result: outcome, Reasons: reasons, Model: r.Model,
		TokensIn: r.TokensIn, TokensOut: r.TokensOut, LatencyMs: r.LatencyMs})
	if err != nil {
		return PrecheckApplied{}, fmt.Errorf("precheck result: %w", err)
	}
	return s.finishPrecheck(ctx, tx, tm, b, sub, trig, outcome, stored, now)
}

// SkipPrecheck applies an ai.task_failed of a pre-check task on tx (B9b, E54): the pre-check could not be done, so the
// poster checks the submission by hand. Same order and the same ignore rules as ApplyPrecheckResult; the submission is
// found through the task recorded by RecordPrecheckTask (none → ErrPrecheckTaskUnknown). Every error code and both
// values of retryable skip the pre-check: ai-service sends ai.task_failed only when it has given the task up.
func (s *Service) SkipPrecheck(ctx context.Context, tx pgx.Tx, tm Timing, f PrecheckFailure, now time.Time) (PrecheckApplied, error) {
	rows, err := bountydb.New(tx).FindSubmissionByPrecheckTask(ctx, f.TaskID)
	if err != nil {
		return PrecheckApplied{}, fmt.Errorf("precheck task lookup: %w", err)
	}
	switch len(rows) {
	case 0:
		return PrecheckApplied{}, ErrPrecheckTaskUnknown
	case 1:
	default:
		return PrecheckApplied{}, fmt.Errorf("%w: task recorded on %d submissions", ErrPrecheckMismatch, len(rows))
	}
	b, sub, err := lockPrecheck(ctx, tx, rows[0].BountyID, rows[0].ID)
	if err != nil {
		return PrecheckApplied{}, err
	}
	if !precheckOpen(b, sub, f.TaskID) {
		return PrecheckApplied{BountyID: b.ID}, nil
	}
	stored, err := json.Marshal(storedFailure{TaskID: f.TaskID, Result: precheckSkipped, ErrorCode: f.ErrorCode, Retryable: f.Retryable})
	if err != nil {
		return PrecheckApplied{}, fmt.Errorf("precheck failure: %w", err)
	}
	return s.finishPrecheck(ctx, tx, tm, b, sub, TrigPrecheckSkipped, precheckSkipped, stored, now)
}

// lockPrecheck locks the bounty row and then the submission row. Unknown ids or a submission of another bounty →
// ErrPrecheckMismatch.
func lockPrecheck(ctx context.Context, tx pgx.Tx, bountyID, submissionID string) (bountydb.Bounty, bountydb.BountySubmission, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if errors.Is(err, yterr.ErrNotFound) {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("%w: unknown bounty", ErrPrecheckMismatch)
	}
	if err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, err
	}
	if !ids.ValidULID(submissionID) {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("%w: malformed submission id", ErrPrecheckMismatch)
	}
	sub, err := bountydb.New(tx).LockSubmission(ctx, submissionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("%w: unknown submission", ErrPrecheckMismatch)
	}
	if err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("lock submission: %w", err)
	}
	if sub.BountyID != b.ID {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("%w: submission of another bounty", ErrPrecheckMismatch)
	}
	return b, sub, nil
}

// precheckOpen reports whether a result of taskID may still decide submission sub of bounty b: the submission has no
// outcome yet, no other task was recorded for it, and it is the bounty's current submission while the bounty waits in
// ai_precheck. false means the result is a duplicate or stale and is ignored.
//
// seq counts per taker (CI-A-013 (2)), so "current" means the current taker's submission with seq = submission_count:
// after a reopen (B8) a pending submission of the old taker can never match the new taker's round.
func precheckOpen(b bountydb.Bounty, sub bountydb.BountySubmission, taskID string) bool {
	if sub.PrecheckStatus != precheckPending {
		return false
	}
	if sub.PrecheckTaskID != nil && *sub.PrecheckTaskID != taskID {
		return false
	}
	return isCurrentSubmission(b, sub)
}

// isCurrentSubmission: b waits in ai_precheck on sub (the current taker's latest submission).
func isCurrentSubmission(b bountydb.Bounty, sub bountydb.BountySubmission) bool {
	return Status(b.Status) == StatusAIPrecheck && b.TakerID != nil && *b.TakerID == sub.TakerID &&
		b.SubmissionCount == sub.Seq
}

// finishPrecheck applies trig to the locked bounty and stores the outcome on the locked submission.
func (s *Service) finishPrecheck(ctx context.Context, tx pgx.Tx, tm Timing, b bountydb.Bounty, sub bountydb.BountySubmission,
	trig Trigger, outcome string, stored []byte, now time.Time) (PrecheckApplied, error) {
	if _, err := s.ApplyWith(ctx, tx, b, trig, nil, now, Effects{Timing: tm}); err != nil {
		return PrecheckApplied{}, err
	}
	n, err := bountydb.New(tx).SetPrecheckOutcome(ctx, bountydb.SetPrecheckOutcomeParams{
		ID: sub.ID, PrecheckStatus: outcome, Result: stored, Now: now,
	})
	if err != nil {
		return PrecheckApplied{}, fmt.Errorf("precheck outcome: %w", err)
	}
	if n != 1 {
		return PrecheckApplied{}, fmt.Errorf("precheck outcome of %s: %d rows updated", sub.ID, n)
	}
	rule, _ := Lookup(Status(b.Status), trig)
	out := PrecheckApplied{Rule: rule.ID, BountyID: b.ID}
	if trig == TrigPrecheckFailed && b.Mode == ModeAI {
		// b is the row before B7: pre_check_count counts the earlier returns, the attempt that just failed is
		// pre_check_count + 1, so the next one is pre_check_count + 2 (the incremented count + 1)
		out.NextVerifyAttempt = int(b.PreCheckCount) + 2
	}
	return out, nil
}

package main

// Agent D (a3), FR-BT-11 part 2: writing an ai.verify_requested for an AI bounty (docs/state-machines.md §1 "AI
// bounties"). Two callers, each on its own transaction:
//
//   - the ai-task-dispatcher, attempt 1, on bounty.published with mode=ai (ai_dispatch_job.go);
//   - the ai-result-handler, attempts 2 and 3, on the transaction that applies B7 to an AI bounty (NextVerify below,
//     CI-D-016 (1)): the pre-check's reasons are in hand there, and the retry cannot be lost between two steps.
//     NOT WIRED YET: ai_result_job.go calls it once a1's ApplyPrecheckResult returns NextVerifyAttempt (CI-D-016 (1));
//     until then a B7 on an AI bounty sends no next attempt and the bounty is refunded at its deadline (B6).
//
// Both record the task on the bounty (bounty.RecordVerifyTask, CI-A-028 (1)) on the same transaction as the outbox
// row: the server applies only the result or failure of the task recorded last. Whether to dispatch is decided by the
// caller's processed_events row, never by bounties.ai_verify_task_id being NULL: the column is cleared whenever a
// result or a failure is applied (CI-A-030 (1)).

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Limits of the ai.verify_requested payload (events/schemas/domain-events.v1.json).
const (
	maxVerifyAttempt     = 3
	maxVerifyFeedback    = 10
	maxVerifyFeedbackLen = 500
)

// verifyRequested is the ai.verify_requested payload (additionalProperties: false). attempt is always written (the
// schema reads an absent attempt as 1); feedback is absent on the first attempt.
type verifyRequested struct {
	TaskID   string   `json:"task_id"`
	BountyID string   `json:"bounty_id"`
	Attempt  int      `json:"attempt"`
	Feedback []string `json:"feedback,omitempty"`
}

var errVerifyRequest = errors.New("ai.verify_requested out of the schema")

// checkVerifyRequest checks attempt and feedback against the schema before anything is written.
func checkVerifyRequest(attempt int, feedback []string) error {
	if attempt < 1 || attempt > maxVerifyAttempt {
		return fmt.Errorf("%w: attempt %d", errVerifyRequest, attempt)
	}
	if attempt == 1 && len(feedback) > 0 {
		return fmt.Errorf("%w: feedback on the first attempt", errVerifyRequest)
	}
	if len(feedback) > maxVerifyFeedback {
		return fmt.Errorf("%w: %d feedback items", errVerifyRequest, len(feedback))
	}
	for i, f := range feedback {
		if utf8.RuneCountInString(f) > maxVerifyFeedbackLen {
			return fmt.Errorf("%w: feedback[%d] too long", errVerifyRequest, i)
		}
	}
	return nil
}

// verifyTasks writes verify tasks; shared by the dispatcher and the NextVerify hook.
type verifyTasks struct {
	Clock clock.Clock
	NewID func() string
}

// write records a new verify task on bountyID and writes its ai.verify_requested to the outbox, both on tx. recorded
// is false, and nothing is written, when the bounty takes no task (bounty.RecordVerifyTask: not a mode=ai bounty in
// open or in_progress).
func (v verifyTasks) write(ctx context.Context, tx pgx.Tx, bountyID string, attempt int, feedback []string) (p verifyRequested, recorded bool, err error) {
	if err := checkVerifyRequest(attempt, feedback); err != nil {
		return verifyRequested{}, false, err
	}
	p = verifyRequested{TaskID: v.NewID(), BountyID: bountyID, Attempt: attempt, Feedback: feedback}
	recorded, err = bounty.RecordVerifyTask(ctx, tx, bountyID, p.TaskID)
	if err != nil || !recorded {
		return verifyRequested{}, false, err
	}
	w := outbox.Writer{Producer: outbox.ProducerWorker, Clock: v.Clock}
	_, err = w.Write(ctx, tx, outbox.Event{Topic: topicAITasks, EventType: eventVerifyRequest, AggregateType: "bounty",
		AggregateID: bountyID, PartitionKey: bountyID, Payload: p})
	if err != nil {
		return verifyRequested{}, false, err
	}
	return p, true, nil
}

// NextVerify is the hook of CI-D-016 (1) with the signature agreed there: ai_result_job.go is to call it (not wired yet) on the transaction
// that applied B7 to a mode=ai bounty, with the next attempt (2 or 3) and the pre-check's reasons as feedback. It
// writes the next ai.verify_requested and records its task. The bounty was put back in in_progress by B7 on this very
// transaction, so a bounty that takes no task is a broken invariant: the error rolls B7 back with it, the consumer
// retries and then dead-letters the result, instead of leaving the bounty without a verifier until its deadline.
func (v verifyTasks) NextVerify(ctx context.Context, tx pgx.Tx, bountyID string, attempt int, feedback []string) error {
	if attempt < 2 {
		return fmt.Errorf("%w: next attempt %d", errVerifyRequest, attempt)
	}
	_, recorded, err := v.write(ctx, tx, bountyID, attempt, feedback)
	if err != nil {
		return fmt.Errorf("next verify attempt of %s: %w", bountyID, err)
	}
	if !recorded {
		return fmt.Errorf("next verify attempt of %s: the bounty took no task right after B7", bountyID)
	}
	return nil
}

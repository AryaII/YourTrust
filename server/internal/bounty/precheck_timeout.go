package bounty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// ParamPrecheckTimeoutMinutes: how long a bounty may wait in ai_precheck for a result (migration 0007, CI-A-013 (3)).
const ParamPrecheckTimeoutMinutes = "bounty.precheck_timeout_minutes"

// storedTimeout is bounty_submissions.ai_precheck_result after B9b by the timeout scan: no result and no task_failed
// arrived within TimeoutMinutes. task_id is the recorded task, if the dispatcher recorded one.
type storedTimeout struct {
	TaskID         string `json:"task_id,omitempty"`
	Result         string `json:"result"`
	ErrorCode      string `json:"error_code"`
	TimeoutMinutes int64  `json:"timeout_minutes"`
}

// precheckTimeoutCode is the error_code stored for a pre-check skipped by the timeout scan (an internal marker, not
// an API error code: getBounty shows only precheck_status=skipped and ai_precheck_skipped).
const precheckTimeoutCode = "PRECHECK_TIMEOUT"

// ExpirePrechecks is the pre-check timeout scan (B9b, reason precheck_skipped; CI-A-013 (3)): a bounty whose current
// submission entered ai_precheck more than bounty.precheck_timeout_minutes ago and still has no outcome goes to
// pending_acceptance with ai_precheck_skipped, as if ai-service had given the task up (E54). The poster then checks the
// submission by hand. No points move.
//
// The parameter is read once per run, before any transaction. Candidates are listed without a lock and paged on
// (entered_at, id); each one gets its own transaction that locks the bounty with FOR UPDATE SKIP LOCKED while
// re-checking the status, then locks the current submission and re-checks that it is still pending and still past
// the cutoff. A result that arrives at the same moment (ApplyPrecheckResult or SkipPrecheck lock the same bounty row
// first) wins or loses as a whole: if it holds the row, the scan skips it and finds it moved on the next tick; if the
// scan holds it, the result sees the submission decided and is ignored. A second run or a second worker changes
// nothing. It returns how many bounties it moved.
func (s *Service) ExpirePrechecks(ctx context.Context, pool *pgxpool.Pool, limit int32) (int, error) {
	tm, err := s.TimingConfig(ctx)
	if err != nil {
		return 0, fmt.Errorf("precheck timeout scan: %w", err)
	}
	mins, err := s.Params.Int(ctx, ParamPrecheckTimeoutMinutes)
	if err != nil {
		return 0, fmt.Errorf("precheck timeout scan: %w", err)
	}
	if mins <= 0 {
		return 0, fmt.Errorf("precheck timeout scan: %s must be positive, got %d", ParamPrecheckTimeoutMinutes, mins)
	}
	timeout := time.Duration(mins) * time.Minute
	cur := bountydb.ListPrecheckDueParams{Cutoff: s.Clock.Now().Add(-timeout), AfterEntered: scanStart, AfterID: "", Lim: limit}
	return scanEach(ctx, limit,
		func(ctx context.Context) ([]string, error) {
			rows, err := bountydb.New(pool).ListPrecheckDue(ctx, cur)
			if err != nil {
				return nil, fmt.Errorf("precheck timeout scan: %w", err)
			}
			out := make([]string, len(rows))
			for i, r := range rows {
				out[i] = r.ID
			}
			if len(rows) > 0 {
				last := rows[len(rows)-1]
				cur.AfterEntered, cur.AfterID = last.EnteredAt, last.ID
			}
			return out, nil
		},
		func(ctx context.Context, id string) (bool, error) {
			return s.expirePrecheckOne(ctx, pool, tm, mins, timeout, id)
		},
		"precheck timeout bounty")
}

// expirePrecheckOne applies B9b to bounty id in its own transaction; false when the row is busy, no longer waiting,
// or its current submission is not yet past the timeout.
func (s *Service) expirePrecheckOne(ctx context.Context, pool *pgxpool.Pool, tm Timing, mins int64, timeout time.Duration, id string) (bool, error) {
	moved := false
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		now := s.Clock.Now()
		q := bountydb.New(tx)
		rows, err := q.LockPrecheckDue(ctx, id)
		if err != nil || len(rows) == 0 {
			return err
		}
		b := rows[0]
		if b.TakerID == nil {
			return fmt.Errorf("ai_precheck without a taker")
		}
		subID, err := q.GetCurrentSubmission(ctx, bountydb.GetCurrentSubmissionParams{BountyID: b.ID, TakerID: *b.TakerID, Seq: b.SubmissionCount})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("ai_precheck without a current submission")
		}
		if err != nil {
			return fmt.Errorf("current submission: %w", err)
		}
		sub, err := q.LockSubmission(ctx, subID)
		if err != nil {
			return fmt.Errorf("lock submission: %w", err)
		}
		if sub.PrecheckStatus != precheckPending || !isCurrentSubmission(b, sub) || sub.CreatedAt.After(now.Add(-timeout)) {
			return nil
		}
		task := ""
		if sub.PrecheckTaskID != nil {
			task = *sub.PrecheckTaskID
		}
		stored, err := json.Marshal(storedTimeout{TaskID: task, Result: precheckSkipped, ErrorCode: precheckTimeoutCode, TimeoutMinutes: mins})
		if err != nil {
			return fmt.Errorf("precheck timeout: %w", err)
		}
		if _, err := s.finishPrecheck(ctx, tx, tm, b, sub, TrigPrecheckSkipped, precheckSkipped, stored, now); err != nil {
			return err
		}
		moved = true
		return nil
	})
	return moved, err
}

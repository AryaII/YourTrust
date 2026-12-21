package bounty

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// ExpireDeadlines is the deadline scan of FR-BT-4: every open bounty whose deadline has passed is refunded (B3,
// reason no_taker) and every in_progress one too (B6, reason deadline_missed). Both post P-REFUND + P-RELEASE; the
// fee is kept (E2, E3).
//
// Each bounty gets its own transaction: lock the row with FOR UPDATE SKIP LOCKED while re-checking status and
// deadline, then Apply. A row that a request holds (a submit or a cancel in flight) is skipped and seen again on
// the next run; a row that is no longer due (submitted, cancelled, refunded by another worker) is not matched. So
// running the scan twice, or in two workers at once, changes nothing the second time. One transaction per bounty
// keeps the lock order of every request (bounty row, then that bounty's accounts in ascending id order): a batch
// holding several posters' accounts could deadlock with a settle that locks the same accounts in another order.
//
// It reads limit candidates per pass and pages forward on (deadline, id) until a pass comes back short. A bounty
// whose transition fails is reported once in the returned error and the scan goes on with the others; a skipped or
// failed bounty is retried on the next run. It returns how many bounties it moved.
func (s *Service) ExpireDeadlines(ctx context.Context, pool *pgxpool.Pool, limit int32) (int, error) {
	total := 0
	var errs []error
	// The run's horizon is fixed at its start; the cursor walks (deadline, id) forward, so every due row is tried
	// at most once per run and a block of busy or failing rows cannot starve the rows behind it.
	cur := bountydb.ListDeadlineDueParams{Now: s.Clock.Now(), AfterDeadline: scanStart, AfterID: "", Lim: limit}
	for {
		cands, err := bountydb.New(pool).ListDeadlineDue(ctx, cur)
		if err != nil {
			return total, errors.Join(append(errs, fmt.Errorf("deadline scan: %w", err))...)
		}
		for _, c := range cands {
			if ctx.Err() != nil {
				return total, errors.Join(append(errs, ctx.Err())...)
			}
			ok, err := s.expireOne(ctx, pool, c.ID)
			if err != nil {
				errs = append(errs, fmt.Errorf("expire bounty %s: %w", c.ID, err))
				continue
			}
			if ok {
				total++
			}
		}
		if len(cands) < int(limit) {
			return total, errors.Join(errs...)
		}
		last := cands[len(cands)-1]
		cur.AfterDeadline, cur.AfterID = last.Deadline, last.ID
	}
}

// scanStart is before every deadline (bounties exist only after 2026).
var scanStart = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// expireOne applies B3 or B6 to bounty id in its own transaction; false when the row is busy or no longer due.
func (s *Service) expireOne(ctx context.Context, pool *pgxpool.Pool, id string) (bool, error) {
	moved := false
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		now := s.Clock.Now()
		rows, err := bountydb.New(tx).LockDeadlineDue(ctx, bountydb.LockDeadlineDueParams{ID: id, Now: now})
		if err != nil || len(rows) == 0 {
			return err
		}
		if _, err := s.Apply(ctx, tx, rows[0], TrigDeadlinePassed, nil, now); err != nil {
			return err
		}
		moved = true
		return nil
	})
	return moved, err
}

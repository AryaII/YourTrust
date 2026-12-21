package bounty

import (
	"context"
	"errors"
	"fmt"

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
// It handles at most limit candidates per pass and repeats while a full pass made progress. A bounty whose
// transition fails is logged in the returned error and the scan goes on with the others. It returns how many
// bounties it moved.
func (s *Service) ExpireDeadlines(ctx context.Context, pool *pgxpool.Pool, limit int32) (int, error) {
	total := 0
	var errs []error
	for {
		cands, err := bountydb.New(pool).ListDeadlineDue(ctx, bountydb.ListDeadlineDueParams{Now: s.Clock.Now(), Lim: limit})
		if err != nil {
			return total, errors.Join(append(errs, fmt.Errorf("deadline scan: %w", err))...)
		}
		moved := 0
		for _, id := range cands {
			if ctx.Err() != nil {
				return total, errors.Join(append(errs, ctx.Err())...)
			}
			ok, err := s.expireOne(ctx, pool, id)
			if err != nil {
				errs = append(errs, fmt.Errorf("expire bounty %s: %w", id, err))
				continue
			}
			if ok {
				moved++
			}
		}
		total += moved
		if len(cands) < int(limit) || moved == 0 {
			return total, errors.Join(errs...)
		}
	}
}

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

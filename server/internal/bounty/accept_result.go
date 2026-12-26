package bounty

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// errResponseWindowClosed: a request for arbitration (B13) that arrives once due_at of a rejected bounty has passed.
// The taker has not answered the rejection within 48 h, so the rejection is deemed accepted (FR-BT-7) and the no-reply
// scan refunds the bounty; the request is refused and writes nothing (docs/contract-issues.md CI-A-022 (3)).
var errResponseWindowClosed = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "答复期已过，系统已视为接受验收结果")

// AcceptResult is B12 by the taker (FR-BT-7): the taker accepts the poster's rejection. One transaction (the
// idempotency one): lock the bounty row (unknown or malformed id → 404) → caller is not the taker (the poster, a
// stranger, or any caller while no taker is set) → 403 FORBIDDEN → Apply(TrigAcceptResult): only from rejected, else
// 409 ILLEGAL_STATE_TRANSITION; refunded, P-REFUND (reward back to the poster, the 1-point fee kept) + P-RELEASE (hold
// back, skipped for mode=ai), due_at cleared, reason result_accepted.
//
// The no-reply scan locks the same row with SKIP LOCKED: if the scan holds it, this call waits and then sees refunded
// (409); if this call holds it, the scan skips the row and next time no longer matches it. An accept-result after
// due_at that the scan has not reached yet is still allowed: B12 has no time guard (docs/state-machines.md B12 guard
// is —) and the money result is the same as the scan's.
func (s *Service) AcceptResult(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (oapi.BountyStatusResult, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if b.TakerID == nil || *b.TakerID != callerID {
		return oapi.BountyStatusResult{}, yterr.ErrForbidden
	}
	nb, err := s.Apply(ctx, tx, b, TrigAcceptResult, &callerID, now)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return statusResult(nb), nil
}

// AutoAcceptResult is the 48 h no-reply scan of FR-BT-7 (B12, reason auto_result_accepted, actor system): every
// rejected bounty whose due_at (set by B11 to now + bounty.taker_response_hours) has passed is refunded with P-REFUND
// + P-RELEASE. Same shape as AutoAccept: candidates listed without a lock and paged on (due_at, id), then one
// transaction per bounty that locks it with FOR UPDATE SKIP LOCKED while re-checking status and due_at. A row the
// taker's accept-result holds is skipped; a row that is no longer rejected is not matched, so a second run or a
// second worker changes nothing. One failing bounty is reported in the returned error and the others go on. It
// returns how many bounties it refunded. B12 needs no config_params, so the transaction uses only its own connection.
func (s *Service) AutoAcceptResult(ctx context.Context, pool *pgxpool.Pool, limit int32) (int, error) {
	cur := bountydb.ListResponseDueParams{Now: s.Clock.Now(), AfterDue: scanStart, AfterID: "", Lim: limit}
	return scanEach(ctx, limit,
		func(ctx context.Context) ([]string, error) {
			rows, err := bountydb.New(pool).ListResponseDue(ctx, cur)
			if err != nil {
				return nil, fmt.Errorf("no-reply scan: %w", err)
			}
			out := make([]string, len(rows))
			for i, r := range rows {
				out[i] = r.ID
			}
			if len(rows) > 0 {
				last := rows[len(rows)-1]
				cur.AfterDue, cur.AfterID = last.DueAt, last.ID
			}
			return out, nil
		},
		func(ctx context.Context, id string) (bool, error) { return s.autoAcceptResultOne(ctx, pool, id) },
		"auto-accept-result bounty")
}

// autoAcceptResultOne applies B12 (auto_accept_result) to bounty id in its own transaction; false when the row is busy
// or no longer due.
func (s *Service) autoAcceptResultOne(ctx context.Context, pool *pgxpool.Pool, id string) (bool, error) {
	moved := false
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		now := s.Clock.Now()
		rows, err := bountydb.New(tx).LockResponseDue(ctx, bountydb.LockResponseDueParams{ID: id, Now: now})
		if err != nil || len(rows) == 0 {
			return err
		}
		if _, err := s.Apply(ctx, tx, rows[0], TrigAutoAcceptResult, nil, now); err != nil {
			return err
		}
		moved = true
		return nil
	})
	return moved, err
}

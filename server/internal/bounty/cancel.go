package bounty

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Cancel is B4 (FR-BT-2, E2): the poster cancels an open bounty. One transaction (the idempotency one): lock the
// bounty row, then Apply: open → cancelled, P-REFUND (reward back) + P-RELEASE (hold back), the 1-point fee stays
// in platform_income. Unknown bounty → 404; caller is not the poster → 403; any status but open → 409
// ILLEGAL_STATE_TRANSITION (a concurrent take or a second cancel waits on the row lock, then sees the new status).
//
// A bounty whose deadline has passed but which the B3 scan has not reached yet is still open, so the poster may
// cancel it; the money result is the same as B3 (reward and hold back, fee kept), only the end status differs.
func (s *Service) Cancel(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (oapi.BountyStatusResult, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if b.PosterID != callerID {
		return oapi.BountyStatusResult{}, yterr.ErrForbidden
	}
	nb, err := s.Apply(ctx, tx, b, TrigCancel, &callerID, now)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return oapi.BountyStatusResult{BountyId: nb.ID, Status: oapi.BountyStatusResultStatus(nb.Status), Version: int(nb.Version)}, nil
}

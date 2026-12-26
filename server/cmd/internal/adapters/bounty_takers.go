package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// BountyTakers is account.BountyTakers for the reputation-bounty consumer (docs/state-machines.md §8 bounty_accepted;
// CI-B-016 (2), option (a)): the taker and the claim come from bounty.TakerOf, the domain from claim.Directory. Both
// run on the caller's transaction, never on a second pool connection (AGENTS.md §8). Agent B.
type BountyTakers struct{}

var _ account.BountyTakers = BountyTakers{}

// AcceptedTaker returns the taker of bountyID and the domain of its claim. An unknown bounty is
// account.ErrBountyNotFound; a bounty without a taker is ("", "", nil), which the handler dead-letters.
//
// claim.Directory.Claim locks the claim row FOR SHARE until the transaction ends. The reputation transaction never
// updates claims, so the share lock cannot be upgraded into a deadlock (claim/api.go); it only makes a fold that runs
// at the same instant wait for this short transaction.
func (BountyTakers) AcceptedTaker(ctx context.Context, tx pgx.Tx, bountyID string) (takerID, domain string, err error) {
	ref, err := bounty.TakerOf(ctx, tx, bountyID)
	switch {
	case errors.Is(err, bounty.ErrBountyNotFound):
		return "", "", account.ErrBountyNotFound
	case errors.Is(err, bounty.ErrNoTaker):
		return "", "", nil
	case err != nil:
		return "", "", err
	}
	info, err := claim.Directory{}.Claim(ctx, tx, ref.ClaimID)
	if err != nil {
		return "", "", fmt.Errorf("claim of bounty %s: %w", bountyID, err)
	}
	return ref.TakerID, info.Domain, nil
}

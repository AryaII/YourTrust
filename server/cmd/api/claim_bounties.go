package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// claimBounties adapts module bounty's exported bounty.TakerOf to claim.BountyChecker, so addFavourite can check a
// bounty target (FR-CL-7) without module claim reading the bounties table. It lives in cmd/ (the composition root), so
// neither module imports the other. Read-only, no lock, on the caller's transaction (AGENTS.md §8).
type claimBounties struct{}

var _ claim.BountyChecker = claimBounties{}

// BountyExists: a bounty with or without a taker exists; only bounty.ErrBountyNotFound means it does not.
func (claimBounties) BountyExists(ctx context.Context, tx pgx.Tx, bountyID string) (bool, error) {
	_, err := bounty.TakerOf(ctx, tx, bountyID)
	switch {
	case err == nil, errors.Is(err, bounty.ErrNoTaker):
		return true, nil
	case errors.Is(err, bounty.ErrBountyNotFound):
		return false, nil
	default:
		return false, err
	}
}

// BountyClaims gives the claim of each bounty for the titles of listFavourites (CI-B-023 (4)). Module bounty exports
// the claim of a bounty only with its taker (bounty.TakerOf), so a bounty without a taker (open, cancelled before a
// take, reopened) is absent and its row has no title, and the read is one TakerOf per bounty (at most a page, 50).
// docs/contract-issues.md CI-B-027 asks a1 for a batch read of the claim of any bounty; this method is then the only
// place to change.
func (claimBounties) BountyClaims(ctx context.Context, tx pgx.Tx, bountyIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(bountyIDs))
	for _, id := range bountyIDs {
		ref, err := bounty.TakerOf(ctx, tx, id)
		switch {
		case err == nil:
			out[id] = ref.ClaimID
		case errors.Is(err, bounty.ErrNoTaker), errors.Is(err, bounty.ErrBountyNotFound):
		default:
			return nil, err
		}
	}
	return out, nil
}

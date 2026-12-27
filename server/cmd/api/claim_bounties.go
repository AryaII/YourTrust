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

package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// voteClaims adapts claim.Directory (module claim owns the claims table) to vote.Claims. It lives in cmd/ (the
// composition root), so neither module imports the other. The read runs on the caller's transaction, FOR SHARE.
type voteClaims struct{ dir claim.Directory }

var _ vote.Claims = voteClaims{}

func (v voteClaims) Claim(ctx context.Context, tx pgx.Tx, id string) (vote.ClaimInfo, error) {
	c, err := v.dir.Claim(ctx, tx, id)
	if errors.Is(err, claim.ErrNotFound) {
		return vote.ClaimInfo{}, vote.ErrClaimNotFound
	}
	if err != nil {
		return vote.ClaimInfo{}, err
	}
	return vote.ClaimInfo{Folded: c.Folded, CreatorID: c.CreatorID}, nil
}

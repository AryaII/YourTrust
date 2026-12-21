package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// claimVotes adapts vote.Reader (module vote owns the votes table) to claim.Votes for getClaim. It lives in cmd/
// (the composition root), so neither module imports the other. Both reads run on the caller's transaction.
type claimVotes struct{ r vote.Reader }

var _ claim.Votes = claimVotes{}

func (v claimVotes) Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error) {
	return v.r.Stats(ctx, tx, claimID)
}

func (v claimVotes) Mine(ctx context.Context, tx pgx.Tx, claimID, userID string) (oapi.MyVotes, error) {
	return v.r.Mine(ctx, tx, claimID, userID)
}

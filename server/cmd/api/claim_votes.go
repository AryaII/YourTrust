package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// claimVotes adapts vote.Reader (module vote owns the votes table) to claim.Votes for getClaim. It lives in cmd/
// (the composition root), so neither module imports the other. Stats runs on the caller's transaction; Mine on the
// querier it is given (the pool, with no transaction open).
type claimVotes struct{ r vote.Reader }

var _ claim.Votes = claimVotes{}

func (v claimVotes) Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error) {
	return v.r.Stats(ctx, tx, claimID)
}

func (v claimVotes) RecentVoters(ctx context.Context, tx pgx.Tx, claimIDs []string, since time.Time) (map[string][]string, error) {
	return v.r.RecentVoters(ctx, tx, claimIDs, since)
}

func (v claimVotes) Mine(ctx context.Context, q claimdb.DBTX, claimID, userID string) (oapi.MyVotes, error) {
	return v.r.Mine(ctx, q, claimID, userID)
}

// votePages adapts claim.PageCache to vote.ClaimPages: castVote and removeLike drop the cached claim page after
// their commit, so the voter's next getClaim shows the new counts (FR-CL-4, NFR-CACHE).
type votePages struct{ p claim.PageCache }

var _ vote.ClaimPages = votePages{}

func (v votePages) Forget(ctx context.Context, claimID string) { v.p.Forget(ctx, claimID) }

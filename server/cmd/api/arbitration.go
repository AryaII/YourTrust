package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// withArbitration returns bd with its Arbitrations reader set, and the deps of module arbitration built from the same
// handles: arbitration drives bounty's B13 and B15 through adapters.ArbitrationBounties, reads nicknames through
// account.Directory, reads arbitrator eligibility through adapters.Arbitrators and opens no ticket until module B's
// ticket writer replaces NoTickets (docs/contract-issues.md CI-A-022). modules and the FR-AR tests both call it, so
// the tests mount what production mounts.
func withArbitration(bd bounty.Deps) (bounty.Deps, arbitration.Deps) {
	bd.Arbitrations = bountyArbitrations{}
	return bd, arbitration.Deps{
		Pool: bd.Pool, Redis: bd.Redis, NS: bd.NS, Clock: bd.Clock, Gates: bd.Gates, Log: bd.Log,
		Bounties: adapters.ArbitrationBounties{Side: bounty.NewArbitrationSide(bd)}, Users: account.Directory{},
		Claims:  arbitrationClaims{},
		Reviews: arbitrationReviews(bd.Pool, bd.Redis, bd.NS, bd.Clock, bd.Log),
		Tickets: arbitration.NoTickets{}, Arbitrators: adapters.Arbitrators{},
	}
}

// arbitrationReviews is module B's claim side of review arbitration (FR-RV-8) with the claim-page cache it drops
// after a C7, C8 or C9 commits.
func arbitrationReviews(pool *pgxpool.Pool, rdb *goredis.Client, n ns.NS, clk clock.Clock, log *slog.Logger) adapters.Reviews {
	return adapters.Reviews{Side: review.NewArbitrationSide(review.Deps{
		Pool: pool, Clock: clk, Log: log, Pages: claim.PageCache{Redis: rdb, NS: n, Log: log},
	})}
}

// arbitrationClaims gives module arbitration the claim titles of listMyArbitrations through the same read-only claim
// reader as the bounty hall (sqlDirectory.ClaimRefs, CI-040), on the caller's transaction.
type arbitrationClaims struct{}

var _ arbitration.Claims = arbitrationClaims{}

func (arbitrationClaims) Titles(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]string, error) {
	refs, err := sqlDirectory{}.ClaimRefs(ctx, tx, claimIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(refs))
	for id, c := range refs {
		out[id] = c.Title
	}
	return out, nil
}

// bountyArbitrations gives module bounty the arbitration id of a bounty (BountyDetail.arbitration_id).
type bountyArbitrations struct{}

var _ bounty.Arbitrations = bountyArbitrations{}

func (bountyArbitrations) ForBounty(ctx context.Context, tx pgx.Tx, bountyID string) (string, error) {
	return arbitration.ForBounty(ctx, tx, bountyID)
}

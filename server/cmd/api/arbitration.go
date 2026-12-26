package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
)

// withArbitration returns bd with its Arbitrations reader set, and the deps of module arbitration built from the same
// handles: arbitration drives bounty's B13 through arbitrationBounties, reads nicknames through account.Directory and
// opens no ticket until module B's ticket writer replaces NoTickets (docs/contract-issues.md CI-A-022). modules and
// the FR-AR-1 tests both call it, so the tests mount what production mounts.
func withArbitration(bd bounty.Deps) (bounty.Deps, arbitration.Deps) {
	bd.Arbitrations = bountyArbitrations{}
	return bd, arbitration.Deps{
		Pool: bd.Pool, Redis: bd.Redis, NS: bd.NS, Clock: bd.Clock, Gates: bd.Gates, Log: bd.Log,
		Bounties: arbitrationBounties{bounty.NewArbitrationSide(bd)}, Users: account.Directory{},
		Tickets: arbitration.NoTickets{},
	}
}

// arbitrationBounties adapts module bounty's ArbitrationSide to arbitration.Bounties (FR-AR-1): the composition root
// is the only place that sees both modules, so neither imports the other (AGENTS.md §3).
type arbitrationBounties struct{ side bounty.ArbitrationSide }

var _ arbitration.Bounties = arbitrationBounties{}

func (a arbitrationBounties) RequestArbitration(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (arbitration.BountyParties, error) {
	p, err := a.side.RequestArbitration(ctx, tx, callerID, bountyID, now)
	if err != nil {
		return arbitration.BountyParties{}, err // platform errors (404, 403, 409) pass through unchanged
	}
	return partiesOf(p), nil
}

func (arbitrationBounties) Parties(ctx context.Context, tx pgx.Tx, bountyID string) (arbitration.BountyParties, error) {
	p, err := bounty.ArbitrationPartiesOf(ctx, tx, bountyID)
	if errors.Is(err, bounty.ErrBountyNotFound) || errors.Is(err, bounty.ErrNoTaker) {
		return arbitration.BountyParties{}, errors.Join(arbitration.ErrBountyNotFound, err)
	}
	if err != nil {
		return arbitration.BountyParties{}, err
	}
	return partiesOf(p), nil
}

func partiesOf(p bounty.ArbitrationParties) arbitration.BountyParties {
	return arbitration.BountyParties{BountyID: p.BountyID, PosterID: p.PosterID, TakerID: p.TakerID, CompensationHold: p.CompensationHold}
}

// bountyArbitrations gives module bounty the arbitration id of a bounty (BountyDetail.arbitration_id).
type bountyArbitrations struct{}

var _ bounty.Arbitrations = bountyArbitrations{}

func (bountyArbitrations) ForBounty(ctx context.Context, tx pgx.Tx, bountyID string) (string, error) {
	return arbitration.ForBounty(ctx, tx, bountyID)
}

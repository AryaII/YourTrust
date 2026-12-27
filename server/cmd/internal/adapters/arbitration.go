package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
)

// ArbitrationBounties adapts module bounty's ArbitrationSide to arbitration.Bounties (FR-AR-1, FR-AR-2): the
// composition root is the only place that sees both modules, so neither imports the other (AGENTS.md §3). Both
// modules are agent A's; this is not a read of B's tables. cmd/api uses all of it, the worker's A2 scan Parties.
type ArbitrationBounties struct{ Side bounty.ArbitrationSide }

var _ arbitration.Bounties = ArbitrationBounties{}

// RequestArbitration is B13; the platform errors of bounty (404, 403, 409) pass through unchanged.
func (a ArbitrationBounties) RequestArbitration(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (arbitration.BountyParties, error) {
	p, err := a.Side.RequestArbitration(ctx, tx, callerID, bountyID, now)
	if err != nil {
		return arbitration.BountyParties{}, err
	}
	return partiesOf(p), nil
}

// Parties reads the poster, the taker, the claim and the hold of a bounty without a lock.
func (ArbitrationBounties) Parties(ctx context.Context, tx pgx.Tx, bountyID string) (arbitration.BountyParties, error) {
	p, err := bounty.ArbitrationPartiesOf(ctx, tx, bountyID)
	if errors.Is(err, bounty.ErrBountyNotFound) || errors.Is(err, bounty.ErrNoTaker) {
		return arbitration.BountyParties{}, errors.Join(arbitration.ErrBountyNotFound, err)
	}
	if err != nil {
		return arbitration.BountyParties{}, err
	}
	return partiesOf(p), nil
}

// CloseArbitration is B15 (outcome poster), B14 (outcome taker, with the compensation input) and B16 (outcome
// mediated, with the ratio of the accepted round).
func (a ArbitrationBounties) CloseArbitration(ctx context.Context, tx pgx.Tx, bountyID string, c arbitration.BountyClose, now time.Time) (arbitration.BountyPaid, error) {
	bc := bounty.ArbitrationClose{Outcome: c.Outcome}
	switch c.Outcome {
	case arbitration.OutcomeTaker:
		bc.Compensation = &bounty.Compensation{
			Arbitrators: c.Arbitrators, PctTaker: c.Pay.PctTaker, PctArbitrators: c.Pay.PctArbitrators,
		}
	case arbitration.OutcomeMediated:
		bc.Mediation = &bounty.Mediation{Ratio: c.Ratio}
	}
	p, err := a.Side.CloseArbitration(ctx, tx, bountyID, bc, now)
	if err != nil {
		return arbitration.BountyPaid{}, err
	}
	return arbitration.BountyPaid{Hold: p.Hold, Taker: p.Taker, Each: p.Each, Platform: p.Platform}, nil
}

func partiesOf(p bounty.ArbitrationParties) arbitration.BountyParties {
	return arbitration.BountyParties{
		BountyID: p.BountyID, ClaimID: p.ClaimID, PosterID: p.PosterID, TakerID: p.TakerID, CompensationHold: p.CompensationHold,
	}
}

// Arbitrators is arbitration.Arbitrators on module B's users, user_domain_reputation, review_votes and claims tables
// (FR-AR-2 eligibility, PRD 2.2 仲裁员: 已是评审员；领域信誉 ≥ 80；完成 5 次以上评审). Read-only, no lock, on the
// caller's transaction (AGENTS.md §8). Replace it with a function of account/api.go once B exports one.
type Arbitrators struct{}

var _ arbitration.Arbitrators = Arbitrators{}

// Eligible: human, status normal (not banned, restricted or muted, as for reviewers), both switches on (the database
// already requires is_reviewer for is_arbitrator), reputation ≥ MinReputation in the claim's domain, at least
// MinReviews completed reviews (votes cast on panels that have closed; a vote on an open panel is not yet a completed
// review), not in Exclude. Ascending id. An unknown claim is an
// error: a bounty always has one.
func (Arbitrators) Eligible(ctx context.Context, tx pgx.Tx, f arbitration.ArbitratorFilter) ([]string, error) {
	var domain string
	err := tx.QueryRow(ctx, `SELECT domain::text FROM claims WHERE id = $1`, f.ClaimID).Scan(&domain)
	if err != nil {
		return nil, fmt.Errorf("claim %s domain: %w", f.ClaimID, err)
	}
	exclude := f.Exclude
	if exclude == nil {
		exclude = []string{}
	}
	rows, err := tx.Query(ctx, `
		SELECT u.id
		FROM users u
		JOIN user_domain_reputation r ON r.user_id = u.id AND r.domain = $1::yt_domain
		WHERE u.kind = 'human' AND u.status = 'normal' AND u.is_reviewer AND u.is_arbitrator
		  AND r.score >= $2::integer
		  AND NOT (u.id = ANY($4::bpchar[]))
		  AND (SELECT count(*) FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
		       WHERE v.reviewer_id = u.id AND v.status = 'voted' AND p.status = 'closed') >= $3::bigint
		ORDER BY u.id`, domain, f.MinReputation, f.MinReviews, exclude)
	if err != nil {
		return nil, fmt.Errorf("eligible arbitrators in %s: %w", domain, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("eligible arbitrators in %s: %w", domain, err)
	}
	return out, nil
}

package adapters

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// NotificationFacts is notification.Facts over module bounty's bounty.ArbitrationPartiesOf, module claim's
// claim.Directory.Heads, module review's review.Dissenters and module arbitration's arbitration.PanelArbitrations, all
// read-only and without a lock on the notifier's transaction (AGENTS.md §8). Agent B.
type NotificationFacts struct{}

var _ notification.Facts = NotificationFacts{}

// Bounty gives the poster, the taker and the claim of a bounty. bounty.ArbitrationPartiesOf is the only export that
// names the poster, and it needs a taker: a bounty without one is notification.ErrNoParties (CI-B-028).
func (NotificationFacts) Bounty(ctx context.Context, tx pgx.Tx, bountyID string) (notification.BountyFacts, error) {
	p, err := bounty.ArbitrationPartiesOf(ctx, tx, bountyID)
	switch {
	case errors.Is(err, bounty.ErrBountyNotFound):
		return notification.BountyFacts{}, notification.ErrUnknown
	case errors.Is(err, bounty.ErrNoTaker):
		return notification.BountyFacts{}, notification.ErrNoParties
	case err != nil:
		return notification.BountyFacts{}, err
	}
	return notification.BountyFacts{ClaimID: p.ClaimID, PosterID: p.PosterID, TakerID: p.TakerID}, nil
}

// ReviewDissenter finds the dissenter of a review-dissent arbitration: module review's closed panels of the claim
// with a dissenter, then module arbitration's PanelArbitrations to find the panel of arbitrationID (CI-B-028 (2)).
// Both read-only, no lock, on the notifier's transaction. "" when no such panel has that case.
func (NotificationFacts) ReviewDissenter(ctx context.Context, tx pgx.Tx, claimID, arbitrationID string) (string, error) {
	dissenters, err := review.Dissenters(ctx, tx, claimID)
	if err != nil || len(dissenters) == 0 {
		return "", err
	}
	panels := make([]string, 0, len(dissenters))
	for id := range dissenters {
		panels = append(panels, id)
	}
	arbs, err := arbitration.PanelArbitrations(ctx, tx, panels)
	if err != nil {
		return "", err
	}
	for panelID, arbID := range arbs {
		if arbID == arbitrationID {
			return dissenters[panelID], nil
		}
	}
	return "", nil
}

// Claims gives the title and the creator of each claim.
func (NotificationFacts) Claims(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]notification.ClaimHead, error) {
	heads, err := claim.Directory{}.Heads(ctx, tx, claimIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]notification.ClaimHead, len(heads))
	for id, h := range heads {
		out[id] = notification.ClaimHead{Title: h.Title, CreatorID: h.CreatorID}
	}
	return out, nil
}

package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// accountRatings adapts bounty.ServiceRatingOf to account.ServiceRatings for PublicProfile.service_rating (FR-BT-8,
// CI-O-008): module account never reads service_ratings or bounty_events. The window (bounty.rating_window_days) is
// read first, then the totals on the pool: getUserProfile holds no transaction, so neither read waits for a second
// connection (AGENTS.md §8).
type accountRatings struct {
	pool   *pgxpool.Pool
	params *params.Reader
	clk    clock.Clock
}

var _ account.ServiceRatings = accountRatings{}

func newAccountRatings(pool *pgxpool.Pool, clk clock.Clock) accountRatings {
	return accountRatings{pool: pool, params: params.New(pool, clk), clk: clk}
}

func (a accountRatings) ServiceRating(ctx context.Context, userID string) (oapi.ServiceRatingSummary, error) {
	window, err := bounty.RatingWindow(ctx, a.params)
	if err != nil {
		return oapi.ServiceRatingSummary{}, err
	}
	return bounty.ServiceRatingOf(ctx, a.pool, userID, window, a.clk.Now())
}

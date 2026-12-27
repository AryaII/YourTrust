package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// accountReviews adapts review.CompletedReviews to account.ReviewCounts for switchArbitrator (FR-AC-6). Module review
// imports module account, so account cannot import review; the composition root joins them. On the caller's
// transaction, never a second pool connection (AGENTS.md §8).
type accountReviews struct{}

var _ account.ReviewCounts = accountReviews{}

func (accountReviews) CompletedReviews(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	return review.CompletedReviews(ctx, tx, userID)
}

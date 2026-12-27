package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// accountAuthors adapts claim.AuthorCounts to account.AuthorCounts for getUserProfile (FR-AC-7): module account never
// reads claims or evidences. One read on the pool; no transaction is open when the profile asks.
type accountAuthors struct{ pool *pgxpool.Pool }

var _ account.AuthorCounts = accountAuthors{}

func (a accountAuthors) AuthorCounts(ctx context.Context, userID string) (int64, int64, error) {
	return claim.AuthorCounts(ctx, a.pool, userID)
}

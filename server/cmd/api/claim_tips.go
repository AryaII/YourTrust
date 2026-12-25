package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// claimTips adapts ledger.TipTotals (module ledger owns the tips table) to claim.Tips, so listEvidences returns
// Evidence.tips_total (CI-A-016 (3)). It lives in cmd/ (the composition root), so neither module imports the other.
// One query for the ids of the page, on the caller's transaction (no second pool connection, AGENTS.md §8).
type claimTips struct{}

var _ claim.Tips = claimTips{}

func (claimTips) Totals(ctx context.Context, tx pgx.Tx, evidenceIDs []string) (map[string]int64, error) {
	return ledger.TipTotals(ctx, tx, evidenceIDs)
}

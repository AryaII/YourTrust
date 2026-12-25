// Package reconcile composes the daily ledger reconciliation (docs/state-machines.md §7, NFR-CONS): the ledger
// module checks its own tables, and what the bounty module's records say each user must hold comes from
// bounty.UserSums, read on the same transaction (CI-A-008 (2)); the author of each tipped evidence (module claim's
// data) comes from adapters.Evidences on that transaction too (CI-A-019 (2)). Neither module reads the other's tables; only cmd/
// combines them (AGENTS.md §3). The worker job (cmd/worker/reconcile_job.go) and the NFR-CONS tests call Run.
package reconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// DiffBountyUnjudged is the diff kind of an ended bounty whose money also moved by P-MEDIATE or P-COMPENSATE (M7),
// which bounty.UserSums does not model yet: reported, never passed silently. Ref = bounty id.
const DiffBountyUnjudged = "bounty_unjudged"

// Querier is what Run opens its transaction on (*pgxpool.Pool). A test that reconciles its own uncommitted drift
// calls InTx on that transaction instead.
type Querier interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

var _ Querier = (*pgxpool.Pool)(nil)

// Run reconciles users (nil = every user, with the global §7 line) in one REPEATABLE READ, READ ONLY transaction, so
// that the bounty sums and the ledger come from one snapshot: a settle committed between two READ COMMITTED reads
// would show a difference that does not exist. It writes nothing.
func Run(ctx context.Context, q Querier, users []string, now time.Time) (ledger.Report, error) {
	tx, err := q.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ledger.Report{}, fmt.Errorf("reconcile begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // read-only: nothing to commit
	return InTx(ctx, tx, users, now)
}

// InTx is Run on the caller's transaction.
func InTx(ctx context.Context, tx pgx.Tx, users []string, now time.Time) (ledger.Report, error) {
	sums, unjudged, err := bounty.UserSums(ctx, tx, users)
	if err != nil {
		return ledger.Report{}, err
	}
	ext := make(map[string]ledger.External, len(sums))
	for u, s := range sums {
		ext[u] = ledger.External{Consumption: s.Fees, Frozen: s.Frozen, In: s.RewardsEarned, Out: s.RewardsPaid}
	}
	rep, err := ledger.Reconcile(ctx, tx, users, ext, adapters.Evidences{}, now)
	if err != nil {
		return ledger.Report{}, err
	}
	for _, id := range unjudged {
		rep.Add(ledger.Diff{Kind: DiffBountyUnjudged, Ref: id})
	}
	return rep, nil
}

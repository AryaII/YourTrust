// Package reconcile composes the daily ledger reconciliation (docs/state-machines.md §7, NFR-CONS): the ledger
// module checks its own tables, and what the bounty module's records say each user must hold comes from
// bounty.UserSums, read on the same transaction (CI-A-008 (2)); the author of each tipped evidence (module claim's
// data) comes from adapters.Evidences on that transaction too (CI-A-019 (2)); the ratio of each mediated bounty
// (B16) comes from arbitration.MediatedRatios on that transaction (FR-AR-3). Neither module reads the other's tables;
// only cmd/ combines them (AGENTS.md §3). The worker job (cmd/worker/reconcile_job.go) and the NFR-CONS tests call Run.
package reconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// DiffBountyUnjudged is the diff kind of an ended bounty whose money the reconciliation cannot rebuild: P-COMPENSATE
// (B14; its split is recorded only in the ledger, CI-A-024), or a mediated bounty (B16) without a mediated case behind
// it. Reported, never passed silently. Ref = bounty id.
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
	unjudged, err = addMediated(ctx, tx, users, ext, unjudged)
	if err != nil {
		return ledger.Report{}, err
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

// addMediated adds what P-MEDIATE moved (B16) to ext: for each bounty completed by mediation, the taker's part
// floor(reward × ratio / 100) (conventions §3, ledger.MediationShares) goes out of the poster and into the taker; the
// rest of the reward stayed with the poster, so it is no movement at all. The ratio comes from module arbitration
// (arbitration.MediatedRatios), the bounty from module bounty, both on tx. A mediated bounty without a mediated case
// or without a taker cannot be judged and is added to unjudged. Only users already in ext are changed: ext holds
// exactly the reconciled users that have a bounty, and both parties of a bounty are among them when reconciled.
func addMediated(ctx context.Context, tx pgx.Tx, users []string, ext map[string]ledger.External, unjudged []string) ([]string, error) {
	med, err := bounty.MediatedBounties(ctx, tx, users)
	if err != nil || len(med) == 0 {
		return unjudged, err
	}
	bids := make([]string, len(med))
	for i, m := range med {
		bids[i] = m.ID
	}
	ratios, err := arbitration.MediatedRatios(ctx, tx, bids)
	if err != nil {
		return unjudged, err
	}
	for _, m := range med {
		ratio, ok := ratios[m.ID]
		if !ok || m.TakerID == "" {
			unjudged = append(unjudged, m.ID)
			continue
		}
		split, err := ledger.MediationShares(m.Reward, ratio)
		if err != nil {
			unjudged = append(unjudged, m.ID)
			continue
		}
		if e, ok := ext[m.PosterID]; ok {
			e.Out += split.Taker
			ext[m.PosterID] = e
		}
		if e, ok := ext[m.TakerID]; ok {
			e.In += split.Taker
			ext[m.TakerID] = e
		}
	}
	return unjudged, nil
}

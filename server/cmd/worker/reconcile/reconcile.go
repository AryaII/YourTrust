// Package reconcile composes the daily ledger reconciliation (docs/state-machines.md §7, NFR-CONS): the ledger
// module checks its own tables, and what the bounty module's records say each user must hold comes from
// bounty.UserSums, read on the same transaction (CI-A-008 (2)); the author of each tipped evidence (module claim's
// data) comes from adapters.Evidences on that transaction too (CI-A-019 (2)); the ratio of each mediated bounty
// (B16) comes from arbitration.MediatedRatios on that transaction (FR-AR-3), and the recorded split of each
// P-COMPENSATE (B14) from arbitration.CompensationSplits and MemberCompensations (CI-A-024). Neither module reads the other's tables;
// only cmd/ combines them (AGENTS.md §3). The worker job (cmd/worker/reconcile_job.go) and the NFR-CONS tests call Run.
package reconcile

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// DiffBountyUnjudged is the diff kind of an ended bounty whose money the reconciliation cannot rebuild: a bounty
// completed through arbitration (B14) without a case closed for the taker whose recorded split makes up its consumed
// hold (addCompensated), or a mediated bounty (B16) without a mediated case behind it. Reported, never passed
// silently. Ref = bounty id.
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
	sums, err := bounty.UserSums(ctx, tx, users)
	if err != nil {
		return ledger.Report{}, err
	}
	ext := make(map[string]ledger.External, len(sums))
	for u, s := range sums {
		ext[u] = ledger.External{Consumption: s.Fees, Frozen: s.Frozen, In: s.RewardsEarned, Out: s.RewardsPaid}
	}
	unjudged, err := addMediated(ctx, tx, users, ext, []string{})
	if err != nil {
		return ledger.Report{}, err
	}
	unjudged, err = addCompensated(ctx, tx, users, ext, unjudged)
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

// addCompensated adds what P-COMPENSATE moved (B14) to ext, from the split module arbitration recorded (CI-A-024,
// migration 0013; arbitration.CompensationSplits and MemberCompensations), never from the ledger:
//
//   - the poster pays the whole hold: the taker's and the arbitrators' parts go out (Out), the platform's part is
//     consumption (docs/state-machines.md §7: only the platform part leaves the users);
//   - the taker gets compensation_taker (In);
//   - each arbitrator gets the sum of its arbitration_members.compensation (In), whether or not it has a bounty of its
//     own, so an entry is made for a reconciled arbitrator that has none.
//
// A completed, non-mediated bounty that went through arbitration but has no case closed for the taker, no taker, a
// hold that was not consumed, a recorded compensation that is not its hold or a platform part below 0 cannot be judged
// and is added to unjudged. Only reconciled users are changed (users nil = every user).
func addCompensated(ctx context.Context, tx pgx.Tx, users []string, ext map[string]ledger.External, unjudged []string) ([]string, error) {
	inScope := func(u string) bool { return users == nil || slices.Contains(users, u) }
	add := func(u string, f func(*ledger.External)) {
		if !inScope(u) {
			return
		}
		e := ext[u]
		f(&e)
		ext[u] = e
	}
	paid, err := arbitration.MemberCompensations(ctx, tx, users)
	if err != nil {
		return unjudged, err
	}
	for u, amount := range paid {
		add(u, func(e *ledger.External) { e.In += amount })
	}
	comp, err := bounty.CompensatedBounties(ctx, tx, users)
	if err != nil || len(comp) == 0 {
		return unjudged, err
	}
	bids := make([]string, len(comp))
	for i, b := range comp {
		bids[i] = b.ID
	}
	splits, err := arbitration.CompensationSplits(ctx, tx, bids)
	if err != nil {
		return unjudged, err
	}
	for _, b := range comp {
		s, ok := splits[b.ID]
		if !ok || b.TakerID == "" || !b.Consumed || s.Compensation != b.Hold || s.Platform() < 0 {
			unjudged = append(unjudged, b.ID)
			continue
		}
		add(b.PosterID, func(e *ledger.External) {
			e.Out += s.Taker + s.Arbitrators
			e.Consumption += s.Platform()
		})
		add(b.TakerID, func(e *ledger.External) { e.In += s.Taker })
	}
	return unjudged, nil
}

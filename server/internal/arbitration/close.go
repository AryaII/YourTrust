package arbitration

// close.go: closing a kind=bounty case, shared by A7 (closed_by vote, FR-AR-2) and A3d (closed_by default, FR-AR-4).
// Outcome poster → B15 (refund + release, no compensation); outcome taker → B14 (settle + P-COMPENSATE of the whole
// hold, FR-AR-5). docs/state-machines.md §1 B14, B15; §2 A3d, A7; §7 P-COMPENSATE; docs/conventions.md §3.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Config keys of the compensation split (config_params, migration 0002). arbitration.compensation_pct_platform is not
// read: the platform takes whatever the taker and the arbitrators do not (conventions §3).
const (
	KeyCompensationPctTaker       = "arbitration.compensation_pct_taker"
	KeyCompensationPctArbitrators = "arbitration.compensation_pct_arbitrators"
)

// LoadCompensation reads the percentages of P-COMPENSATE in force now. Call it before the transaction opens: params
// may query the pool (AGENTS.md §8). A value outside 0..100 is an error, so a broken parameter refuses to pay rather
// than paying wrong amounts.
func (s *Service) LoadCompensation(ctx context.Context) (CompensationConfig, error) {
	get := func(key string) (int64, error) {
		v, err := s.Params.Int(ctx, key)
		if err != nil {
			return 0, fmt.Errorf("config %s: %w", key, err)
		}
		if v < 0 || v > 100 {
			return 0, fmt.Errorf("config %s: %d is outside 0..100", key, v)
		}
		return v, nil
	}
	t, err := get(KeyCompensationPctTaker)
	if err != nil {
		return CompensationConfig{}, err
	}
	a, err := get(KeyCompensationPctArbitrators)
	if err != nil {
		return CompensationConfig{}, err
	}
	return CompensationConfig{PctTaker: t, PctArbitrators: a}, nil
}

// errNotThreeArbitrators: a case that closes for the taker must have exactly three active arbitrators to share the
// compensation (A2 seats three; A8 replaces a recused one before anything else happens).
var errNotThreeArbitrators = errors.New("arbitration: outcome taker needs exactly three active arbitrators")

// caseClose is how a kind=bounty case closes.
type caseClose struct {
	Outcome  string             // OutcomeTaker | OutcomePoster | OutcomeMediated
	ClosedBy string             // ClosedByVote | ClosedByDefault | ClosedByMediation
	Pay      CompensationConfig // outcome taker: the percentages of P-COMPENSATE
	Ratio    int16              // outcome mediated: the ratio of the accepted round (70, 60, 50); 0 otherwise
}

// closeBounty closes the kind=bounty case a (locked FOR UPDATE by the caller in tx, read with its members) from its
// current state as c says, all in tx:
//
//  1. the bounty through Bounties.CloseArbitration: outcome poster → B15; outcome taker → B14, P-SETTLE + P-COMPENSATE
//     of the whole hold, shared by the taker, the three active arbitrators (whether they voted or not, CI-019) and
//     the platform with the percentages in c.Pay; outcome mediated → B16, P-MEDIATE of the reward by c.Ratio and
//     P-RELEASE of the hold; the split it reports is what the case stores;
//  2. the case row: closed, outcome, closed_by, compensation, compensation_taker, due_at cleared (state and version in
//     WHERE); for outcome taker each active seat's arbitration_members.compensation (CI-A-024, migration 0013);
//  3. arbitration.closed on bounty.events (ratio set only for outcome mediated).
//
// Lock order: the case row (held by the caller), then the bounty row, then the ledger accounts in ascending id order.
// Any error leaves the caller's transaction to roll back; nothing is written halfway.
func (s *Service) closeBounty(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, members []arbitrationdb.ArbitrationMember,
	c caseClose, now time.Time) (arbitrationdb.Arbitration, error) {
	if a.Kind != KindBounty || a.BountyID == nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: closeBounty on kind %s", a.ID, a.Kind)
	}
	outcome, closedBy, pay := c.Outcome, c.ClosedBy, c.Pay
	bc := BountyClose{Outcome: outcome}
	var ratio *int16
	if outcome == OutcomeMediated {
		r := c.Ratio
		ratio = &r
		bc.Ratio = int64(c.Ratio)
	}
	var compensation int64
	if outcome == OutcomeTaker {
		if pay.err != nil {
			return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: compensation percentages: %w", a.ID, pay.err)
		}
		n := 0
		for _, m := range members {
			if m.Status == MemberActive {
				if n == len(bc.Arbitrators) {
					return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: %w", a.ID, errNotThreeArbitrators)
				}
				bc.Arbitrators[n] = m.ArbitratorID
				n++
			}
		}
		if n != len(bc.Arbitrators) {
			return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: %w", a.ID, errNotThreeArbitrators)
		}
		bc.Pay = pay
		compensation = a.CompensationHold
	}

	// The bounty first, so the case row records the split it paid; the caller holds the case row's lock, so the
	// order of the two writes changes no lock order, and any error rolls both back.
	paid, err := s.Bounties.CloseArbitration(ctx, tx, *a.BountyID, bc, now)
	if err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: bounty outcome %s: %w", a.ID, outcome, err)
	}
	// The hold copied at A1 is the hold the bounty consumed: they can only differ if a row was changed by hand.
	if paid.Hold != compensation {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: bounty paid %d, case holds %d", a.ID, paid.Hold, compensation)
	}
	if paid.Taker+3*paid.Each+paid.Platform != paid.Hold || paid.Taker < 0 || paid.Each < 0 || paid.Platform < 0 {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: split %+v does not make up the hold", a.ID, paid)
	}
	q := arbitrationdb.New(tx)
	na, err := q.CloseArbitration(ctx, arbitrationdb.CloseArbitrationParams{
		ID: a.ID, FromStatus: a.Status, Version: a.Version, Outcome: outcome, ClosedBy: closedBy,
		Compensation: compensation, CompensationTaker: paid.Taker, Now: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return arbitrationdb.Arbitration{}, errVersionConflict
	}
	if err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("close arbitration: %w", err)
	}
	// CI-A-024: each active seat records its part (the three that P-COMPENSATE paid); recused seats keep 0. The
	// platform's part is the rest: compensation − compensation_taker − Σ members.
	if outcome == OutcomeTaker {
		n, err := q.PayActiveMembers(ctx, arbitrationdb.PayActiveMembersParams{ArbitrationID: a.ID, Each: paid.Each, Now: now})
		if err != nil {
			return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: member compensation: %w", a.ID, err)
		}
		if n != int64(len(bc.Arbitrators)) {
			return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: %d active seats paid: %w", a.ID, n, errNotThreeArbitrators)
		}
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventClosed, AggregateType: aggregateBounty, AggregateID: *a.BountyID,
		PartitionKey: *a.BountyID,
		Payload: closedPayload{
			ArbitrationID: na.ID, BountyID: *na.BountyID, Outcome: outcome, Rounds: na.Round, Ratio: ratio,
			ClosedBy: closedBy, Compensation: na.Compensation,
		},
	}); err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("outbox %s: %w", EventClosed, err)
	}
	return na, nil
}

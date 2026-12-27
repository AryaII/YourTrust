package review

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// ── C4: the end of the observation (FR-RV-4, docs/state-machines.md §3) ──

// Skip reasons of Finalize (logged; no user data).
const (
	FinalSkipLocked      = "locked"        // unknown, or another transaction holds the claim: the next run retries
	FinalSkipState       = "verdict_state" // not provisional (a human action or another scanner won, §0 rule 3)
	FinalSkipPaused      = "paused"        // due_at NULL: a review arbitration is open (C7)
	FinalSkipNotDue      = "not_due"       // the observation has not ended (C8 or C9 restarted it)
	FinalSkipNewEvidence = "new_evidence"  // active evidence created during the observation: C5 reopens the review
)

// Settlement kinds of reputation.settlement_requested (events/schemas/domain-events.v1.json).
const (
	SettleKindSettle    = "settle"
	SettleKindRecompute = "recompute"
)

// FinalizeResult is the outcome of one Finalize call.
type FinalizeResult struct {
	Finalized  bool
	VerdictSeq int32  // the round settled, when Finalized
	Skip       string // why nothing changed (FinalSkip* constants)
}

// Finalize applies C4 to claimID: a provisional claim whose observation ended (due_at <= now) with no active evidence
// created during it becomes final, and reputation.settlement_requested (claim_id, verdict_seq, kind settle) is written
// in the same transaction (§0 rule 2). The settlement itself is the reputation-settler's (Settle): the scan stays
// short, and the event is the durable request.
//
// The claim is locked FOR NO KEY UPDATE SKIP LOCKED (§0 rule 3): a claim another transaction holds (a vote closing a
// panel cannot hold it — the claim is not in review —, but R2's pause, C8, C9 or a second scanner can) is left for
// the next run. Under the lock the state, due_at and the clock are checked again, so a pause (C7) or a restart (C8,
// C9) that committed first wins and the scan writes nothing.
//
// "No new evidence": the current observation started at due_at − review.provisional_observation_hours (C2, C8 and C9
// all set due_at = now + that), so evidence created before it — including evidence stored while an arbitration
// paused the observation, which does not reopen the review (CI-021) — does not count, and neither does evidence
// created after due_at (the observation is over; the scan may run late). due_at stays on the final claim: it is the
// cut-off of the evidence the settlement judges. Evidence stored between C2 and a pause (C7) is no longer seen once C8
// or C9 restarted the observation: open point CI-B-020 (6).
func (s *Service) Finalize(ctx context.Context, claimID string) (FinalizeResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return FinalizeResult{}, err
	}
	now := s.now()
	var res FinalizeResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = FinalizeResult{}
		c, ok, err := s.Claims.TryLock(ctx, tx, claimID)
		switch {
		case err != nil:
			return err
		case !ok:
			res.Skip = FinalSkipLocked
			return nil
		case c.VerdictState != claim.VerdictProvisional:
			res.Skip = FinalSkipState
			return nil
		case c.DueAt == nil:
			res.Skip = FinalSkipPaused
			return nil
		case now.Before(*c.DueAt):
			res.Skip = FinalSkipNotDue
			return nil
		}
		n, err := s.Claims.ActiveEvidenceAfter(ctx, tx, claimID, c.DueAt.Add(-cfg.Observation), *c.DueAt)
		if err != nil {
			return err
		}
		if n > 0 {
			res.Skip = FinalSkipNewEvidence
			return nil
		}
		// kind recompute when this round overturns the verdict of the round before (§3 C6, FR-RV-5): the settler then
		// applies the overturn rules too, in batches per user. Both kinds apply the same roundChanges.
		kind := SettleKindSettle
		if c.VerdictSeq > 0 && c.Verdict != nil {
			prev, err := s.previousRound(ctx, tx, claimID, c.VerdictSeq-1)
			if err != nil {
				return err
			}
			if prev.Verdict != *c.Verdict {
				kind = SettleKindRecompute
			}
		}
		if err := s.Claims.Transition(ctx, tx, claim.VerdictChange{
			ClaimID: claimID, From: claim.VerdictProvisional, To: claim.VerdictFinal, Verdict: c.Verdict, DueAt: c.DueAt,
			Version: c.Version, VerdictSeq: c.VerdictSeq, Now: now,
		}); err != nil {
			return err // ErrVerdictConflict cannot happen under the lock; an error rolls back
		}
		if _, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: TopicClaim, EventType: "reputation.settlement_requested", Version: 1, AggregateType: "claim",
			AggregateID: claimID, PartitionKey: claimID,
			Payload: settlementRequested{ClaimID: claimID, VerdictSeq: c.VerdictSeq, Kind: kind},
		}); err != nil {
			return fmt.Errorf("outbox reputation.settlement_requested: %w", err)
		}
		res.Finalized, res.VerdictSeq = true, c.VerdictSeq
		return nil
	})
	if err != nil {
		return FinalizeResult{}, err
	}
	if res.Finalized {
		s.Pages.Forget(ctx, claimID) // verdict_state is on the claim page
	}
	return res, nil
}

// settlementRequested is the payload of reputation.settlement_requested.
type settlementRequested struct {
	ClaimID    string `json:"claim_id"`
	VerdictSeq int32  `json:"verdict_seq"`
	Kind       string `json:"kind"`
}

// ObservationScanResult counts one run of the observation scan; Next is where the next run continues.
type ObservationScanResult struct {
	Checked, Finalized int
	Next               claim.ObservationCursor
}

// ScanObservation is the observation scan (C4): Finalize on up to limit provisional claims whose due_at has passed,
// oldest deadline first, after cursor (the Next of the previous run). A claim with due_at NULL (paused by a review
// arbitration) is never listed. Running it twice, or on two workers at once, finalizes each claim once and writes one
// settlement request: SKIP LOCKED and the state check under the lock decide.
func (s *Service) ScanObservation(ctx context.Context, limit int32, cursor claim.ObservationCursor) (ObservationScanResult, error) {
	ids, next, err := claim.ObservationDue(ctx, s.Pool, s.now(), limit, cursor)
	if err != nil {
		return ObservationScanResult{}, err
	}
	out := ObservationScanResult{Next: next}
	for _, id := range ids {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := s.Finalize(ctx, id)
		out.Checked++
		if err != nil {
			s.warn(ctx, "observation scan: finalize failed", "claim_id", id, "err", err.Error())
			continue
		}
		if res.Finalized {
			out.Finalized++
		}
	}
	return out, nil
}

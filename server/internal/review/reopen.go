package review

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// ── C5, C6: new evidence reopens the review (FR-RV-5, docs/state-machines.md §3) ──

// SkipPaused is Reopen's skip reason for a provisional claim whose observation a review arbitration pauses (due_at
// NULL, C7): C5 is suppressed while the arbitration is open; the evidence is stored and shown (CI-021).
const SkipPaused = "paused"

// endOfTime bounds "created after the final verdict's cut-off" from above (C6).
var endOfTime = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// Reopen applies C5 or C6 to claimID, in one transaction that locks the claim first (FOR NO KEY UPDATE):
//
//   - C5: a provisional claim (not paused: due_at set) with an active item created during its current observation
//     (after due_at − review.provisional_observation_hours, at or before due_at; the window C4 checks) goes back to
//     in_review: the observation is aborted, the verdict and due_at are cleared, verdict_seq stays.
//   - C6: a final claim with an active item created after due_at (the cut-off its settlement judged) goes back to
//     in_review with verdict_seq + 1. Round n is settled first on the same transaction (Settle's rules, deduplicated
//     by (claim_id, verdict_seq), so a settlement that already ran writes nothing; CI-B-020 (7)): once verdict_seq
//     moved on, the reputation-settler answers superseded for round n.
//
// Both open a new panel by C1's rules ("C5 reuses the independent-evidence rule"): not folded, at least
// review.min_evidence distinct authors and sources among the active items, and 3 eligible reviewers other than the
// members of the panel whose verdict is reopened (CI-B-021 (8), reexaminedPanel); otherwise
// nothing is written and the reopen scan tries again. claim.status_changed and review.panel_opened are written in the
// same transaction. Concurrent calls are serialised by the claim lock: one opens the panel, the others find in_review.
//
// The C6 superadmin recompute (two-person approval, FR-AD-7) is not built: approval_requests has no executor yet.
func (s *Service) Reopen(ctx context.Context, claimID string) (OpenResult, error) {
	return s.reopen(ctx, claimID, false)
}

// SkipLocked is the reopen scan's skip reason for a claim another transaction holds: the next run retries (§0 rule 3).
const SkipLocked = "locked"

// reopen is Reopen; scan takes the claim with SKIP LOCKED (§0 rule 3) instead of waiting for it.
func (s *Service) reopen(ctx context.Context, claimID string, scan bool) (OpenResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return OpenResult{}, err
	}
	steps, err := account.LoadSteps(ctx, s.Params)
	if err != nil {
		return OpenResult{}, err
	}
	now := s.now()
	var res OpenResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = OpenResult{}
		var c claim.ReviewClaim
		if scan {
			var ok bool
			c, ok, err = s.Claims.TryLock(ctx, tx, claimID)
			if err == nil && !ok {
				res.Skip = SkipLocked
				return nil
			}
		} else {
			c, err = s.Claims.Lock(ctx, tx, claimID)
		}
		if errors.Is(err, claim.ErrNotFound) {
			res.Skip = SkipNotFound
			return nil
		}
		if err != nil {
			return err
		}
		if c.Folded {
			res.Skip = SkipFolded
			return nil
		}
		var rule string
		var after, until time.Time
		switch {
		case c.VerdictState == claim.VerdictProvisional && c.DueAt == nil:
			res.Skip = SkipPaused
			return nil
		case c.VerdictState == claim.VerdictProvisional:
			rule, after, until = RuleC5, c.DueAt.Add(-cfg.Observation), *c.DueAt
		case c.VerdictState == claim.VerdictFinal && c.DueAt != nil:
			rule, after, until = RuleC6, *c.DueAt, endOfTime
		default: // no_verdict, in_review; a final claim without a cut-off cannot exist (C4 keeps due_at)
			res.Skip = SkipState
			return nil
		}
		n, err := s.Claims.ActiveEvidenceAfter(ctx, tx, claimID, after, until)
		if err != nil {
			return err
		}
		if n == 0 {
			res.Skip = SkipNoNewEvidence
			return nil
		}
		ind, err := s.Claims.Independent(ctx, tx, claimID, cfg.StripParams)
		if err != nil {
			return err
		}
		if ind.Authors < cfg.MinEvidence || ind.Sources < cfg.MinEvidence {
			res.Skip = SkipFewEvidence
			return nil
		}
		q := reviewdb.New(tx)
		last, err := q.LastPanel(ctx, claimID)
		if err != nil {
			return fmt.Errorf("last panel: %w", err)
		}
		reexamined, err := s.reexaminedPanel(ctx, tx, q, c)
		if err != nil {
			return err
		}
		picked, cands, err := s.drawPanel(ctx, tx, q, cfg, c, reexamined)
		if err != nil {
			return err
		}
		res.Candidates = cands
		if picked == nil {
			res.Skip = SkipFewCandidates
			return nil
		}
		ch := claim.VerdictChange{
			ClaimID: claimID, From: c.VerdictState, To: claim.VerdictInReview, Version: c.Version,
			VerdictSeq: c.VerdictSeq, Now: now,
		}
		if rule == RuleC6 {
			if _, err := s.settleTx(ctx, tx, steps, claimID, c.VerdictSeq); err != nil {
				return fmt.Errorf("settle round %d before C6: %w", c.VerdictSeq, err)
			}
			ch.NextRound, ch.VerdictSeq = true, c.VerdictSeq+1
		}
		if err := s.Claims.Transition(ctx, tx, ch); errors.Is(err, claim.ErrVerdictConflict) {
			res.Skip = SkipLostTransition // cannot happen under the lock; the transaction rolls back nothing written
			return errLostReopen
		} else if err != nil {
			return err
		}
		panelID, err := s.insertPanel(ctx, tx, q, cfg, claimID, last.Round+1, ch.VerdictSeq, picked, now)
		if err != nil {
			return err
		}
		res.PanelID, res.ReviewerIDs, res.Rule = panelID, picked, rule
		return nil
	})
	if errors.Is(err, errLostReopen) {
		return OpenResult{Skip: SkipLostTransition}, nil
	}
	if err != nil {
		return OpenResult{}, err
	}
	if res.PanelID != "" {
		s.Pages.Forget(ctx, claimID) // verdict_state is on the claim page
	}
	return res, nil
}

// errLostReopen rolls back a C6 whose settlement was written when the transition then lost (it cannot under the
// claim lock, but the round's settlement must not commit on its own from here).
var errLostReopen = errors.New("reopen: lost transition")

// ReopenScanResult counts one run of the reopen scan; Next is where the next run continues.
type ReopenScanResult struct {
	Checked, Reopened, FewReviewers int
	Next                            claim.ObservationCursor
}

// ScanReopen is the reopen scan (C5, C6): Reopen on up to limit claims with new evidence after their verdict (claim.
// ReopenCandidates), oldest due_at first, after cursor (the Next of the previous run). It catches a Reopen attempt that
// never ran after a createEvidence commit, a claim that waited for eligible reviewers, and evidence that arrived after
// the observation ended but before C4 made the claim final (C6 then). Running it twice, or on two workers at once,
// opens each panel once (the claim lock and the state condition decide).
func (s *Service) ScanReopen(ctx context.Context, limit int32, cursor claim.ObservationCursor) (ReopenScanResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return ReopenScanResult{}, err
	}
	claimIDs, next, err := claim.ReopenCandidates(ctx, s.Pool, s.now(), cfg.Observation, limit, cursor)
	if err != nil {
		return ReopenScanResult{}, err
	}
	out := ReopenScanResult{Next: next}
	for _, id := range claimIDs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := s.reopen(ctx, id, true)
		out.Checked++
		if err != nil {
			s.warn(ctx, "reopen scan: reopen failed", "claim_id", id, "err", err.Error())
			continue
		}
		if res.PanelID != "" {
			out.Reopened++
		}
		if res.Skip == SkipFewCandidates {
			out.FewReviewers++
		}
	}
	return out, nil
}

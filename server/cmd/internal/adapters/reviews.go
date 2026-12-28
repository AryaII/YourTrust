package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// Reviews adapts module B's review.ArbitrationSide to arbitration.Reviews (FR-RV-8; the names agreed in CI-A-022 (2)).
// The writes (C7, C8, C9) and the locked read (DissentFacts) are B's own functions. Two reads are not exported by B
// yet and are read-only SQL on B's tables here, until B exports them (docs/contract-issues.md CI-A-027 (1)):
// LatestClosedPanel (review_panels, claims) and Panel (review_panels, review_votes, claims). Everything runs on the
// caller's transaction, never on a second pool connection (AGENTS.md §8).
type Reviews struct{ Side review.ArbitrationSide }

var _ arbitration.Reviews = Reviews{}

// reviewErr maps module B's errors to arbitration's, keeping the original in the chain.
func reviewErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, review.ErrPanelNotFound):
		return errors.Join(arbitration.ErrPanelNotFound, err)
	case errors.Is(err, claim.ErrNotFound):
		return errors.Join(arbitration.ErrClaimNotFound, err)
	case errors.Is(err, claim.ErrVerdictConflict):
		return errors.Join(arbitration.ErrVerdictConflict, err)
	}
	return err
}

// LatestClosedPanel is the claim's newest closed panel by the order module B uses (LatestClosedPanel in
// review/queries/review.sql: highest round first), "" when it has none; ErrClaimNotFound for an unknown claim. No lock.
func (Reviews) LatestClosedPanel(ctx context.Context, tx pgx.Tx, claimID string) (string, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM claims WHERE id = $1)`, claimID).Scan(&exists); err != nil {
		return "", fmt.Errorf("claim %s: %w", claimID, err)
	}
	if !exists {
		return "", arbitration.ErrClaimNotFound
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM review_panels WHERE claim_id = $1 AND status = 'closed'
		ORDER BY round DESC LIMIT 1`, claimID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("latest closed panel of %s: %w", claimID, err)
	}
	return id, nil
}

// DissentFacts is review.ArbitrationSide.DissentFacts (panel FOR UPDATE, then the claim FOR NO KEY UPDATE).
func (r Reviews) DissentFacts(ctx context.Context, tx pgx.Tx, panelID string) (arbitration.DissentFacts, error) {
	f, err := r.Side.DissentFacts(ctx, tx, panelID)
	if err != nil {
		return arbitration.DissentFacts{}, reviewErr(err)
	}
	return arbitration.DissentFacts{
		PanelID: f.PanelID, ClaimID: f.ClaimID, DissenterID: f.DissenterID, Decision: f.Decision,
		DissentUntil: f.DissentUntil, IsLatestClosedPanel: f.IsLatestClosedPanel, Provisional: f.Provisional,
		ClaimCreatorID: f.ClaimCreatorID, PanelReviewerIDs: f.PanelReviewerIDs,
	}, nil
}

// Panel reads the panel's claim, the dissenter's vote, the claim's creator and every reviewer who held a task on the
// panel (voted or recused, as review.DissentFacts lists them), without a lock. ErrPanelNotFound for an unknown or open
// panel or one without a dissenter.
func (Reviews) Panel(ctx context.Context, tx pgx.Tx, panelID string) (arbitration.PanelFacts, error) {
	var f arbitration.PanelFacts
	err := tx.QueryRow(ctx, `SELECT p.claim_id, p.dissent_decision, COALESCE(c.verdict, ''), c.creator_id
		FROM review_panels p JOIN claims c ON c.id = p.claim_id
		WHERE p.id = $1 AND p.status = 'closed' AND p.dissent_decision IS NOT NULL`, panelID).
		Scan(&f.ClaimID, &f.Decision, &f.Verdict, &f.ClaimCreatorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return arbitration.PanelFacts{}, arbitration.ErrPanelNotFound
	}
	if err != nil {
		return arbitration.PanelFacts{}, fmt.Errorf("panel %s: %w", panelID, err)
	}
	rows, err := tx.Query(ctx, `SELECT reviewer_id FROM review_votes WHERE panel_id = $1 ORDER BY reviewer_id`, panelID)
	if err != nil {
		return arbitration.PanelFacts{}, fmt.Errorf("panel %s reviewers: %w", panelID, err)
	}
	if f.PanelReviewerIDs, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return arbitration.PanelFacts{}, fmt.Errorf("panel %s reviewers: %w", panelID, err)
	}
	return f, nil
}

// PauseObservation is C7.
func (r Reviews) PauseObservation(ctx context.Context, tx pgx.Tx, claimID string) error {
	return reviewErr(r.Side.PauseObservation(ctx, tx, claimID))
}

// ResumeObservation is C8. acceptedAt is the time the arbitration was accepted: evidence between the deciding panel's
// close and it sends the claim to C5 (CI-B-020 (6), CI-A-027 (3)).
func (r Reviews) ResumeObservation(ctx context.Context, tx pgx.Tx, claimID string, acceptedAt, now time.Time) error {
	return reviewErr(r.Side.ResumeObservation(ctx, tx, claimID, acceptedAt, now))
}

// FlipVerdict is C9; acceptedAt as in ResumeObservation.
func (r Reviews) FlipVerdict(ctx context.Context, tx pgx.Tx, panelID string, acceptedAt, now time.Time) error {
	return reviewErr(r.Side.FlipVerdict(ctx, tx, panelID, acceptedAt, now))
}

// Forget drops the cached claim page (claim.PageCache in production).
func (r Reviews) Forget(ctx context.Context, claimID string) { r.Side.Forget(ctx, claimID) }

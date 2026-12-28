package review

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others that their api.go does not give; cmd/ fills it in.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// Summaries gives listAssignedReviews the ClaimSummary of each claim (module claim; cmd/ adapts claim.LookupReader).
// It runs on the pool, with no transaction open. A folded or unknown claim is absent from the map.
type Summaries interface {
	Summaries(ctx context.Context, claimIDs []string) (map[string]oapi.ClaimSummary, error)
}

// ClaimPages drops the cached claim page after a committed verdict change (claim.PageCache in production).
type ClaimPages interface {
	Forget(ctx context.Context, claimID string)
}

// Decisions of a reviewer (review_votes.decision, CI-001): two identical decisions other than insufficient make the
// verdict.
const (
	DecisionSupported    = "supported"
	DecisionRefuted      = "refuted"
	DecisionInsufficient = "insufficient"
)

// GroupReputationSettler is the consumer group of events/topics.yaml that settles a final verdict's reputation
// (docs/state-machines.md §8, FR-RV-4): reputation.settlement_requested on claim.events, idempotent on
// (claim_id, verdict_seq).
const GroupReputationSettler = "reputation-settler"

// ── The claim side of review-dissent arbitration (FR-RV-8, a1's arbitration.Reviews; CI-A-022 (2)) ──

// ArbitrationSide is what module arbitration drives on a claim under review arbitration: the facts R2 checks and the
// effects C7 (pause the observation), C8 (restart it) and C9 (flip the verdict and restart it). Every method runs on
// the caller's transaction and takes no second pool connection (AGENTS.md §8); the caller drops the cached claim page
// with Forget after its commit. cmd/ adapts it to arbitration.Reviews once a1 declares that interface.
type ArbitrationSide struct{ svc *Service }

// NewArbitrationSide builds the ArbitrationSide from the module's dependencies (Clock, Pages).
func NewArbitrationSide(d Deps) ArbitrationSide { return ArbitrationSide{svc: NewService(d)} }

// ErrPanelNotFound is returned by ArbitrationSide.DissentFacts and FlipVerdict for an unknown or still open panel.
var ErrPanelNotFound = errors.New("review panel not found")

// DissentFacts is what R2 checks (docs/state-machines.md §2.1), read with the panel and the claim locked.
type DissentFacts struct {
	PanelID             string
	ClaimID             string
	DissenterID         *string    // review_panels.dissent_reviewer_id; nil: no dissent (R1 did not fire)
	Decision            *string    // the dissenter's own vote (supported | refuted)
	DissentUntil        *time.Time // the end of the dissent window
	IsLatestClosedPanel bool       // this is the claim's newest closed panel
	Provisional         bool       // the claim's verdict_state is provisional
	ClaimCreatorID      string
	PanelReviewerIDs    []string // everyone who held a task on the panel (voted or recused), ascending
}

// PanelFacts is what module arbitration reads about a closed panel with a dissenter without a lock: in
// getArbitration's read-only transaction and for the exclusions of the A2 draw (CI-A-027 (1)).
type PanelFacts struct {
	ClaimID          string
	Decision         string   // the dissenter's vote (supported | refuted)
	Verdict          string   // the claim's current verdict, "" when it has none
	ClaimCreatorID   string   // excluded from the draw (R3)
	PanelReviewerIDs []string // everyone who held a task on the panel (voted or recused), ascending; as DissentFacts
}

// LatestClosedPanel returns the id of claimID's newest closed panel (highest round), "" when it has none; an unknown
// claim → claim.ErrNotFound. One or two reads on tx (the caller's transaction, read-only allowed), no lock; R2 then
// locks the panel with DissentFacts (CI-A-027 (1)).
func LatestClosedPanel(ctx context.Context, tx pgx.Tx, claimID string) (string, error) {
	if _, err := claim.Peek(ctx, tx, claimID); err != nil {
		return "", err
	}
	return latestClosed(ctx, reviewdb.New(tx), claimID)
}

// Panel returns the facts of panelID without a lock (CI-A-027 (1)). ErrPanelNotFound for an unknown or open panel,
// or one without a dissenter (only such a panel can have an arbitration).
func Panel(ctx context.Context, tx pgx.Tx, panelID string) (PanelFacts, error) {
	q := reviewdb.New(tx)
	p, err := q.PanelForArbitration(ctx, panelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PanelFacts{}, ErrPanelNotFound
	}
	if err != nil {
		return PanelFacts{}, fmt.Errorf("panel %s: %w", panelID, err)
	}
	if p.Status != "closed" || p.DissentDecision == nil {
		return PanelFacts{}, ErrPanelNotFound
	}
	c, err := claim.Peek(ctx, tx, p.ClaimID)
	if err != nil {
		return PanelFacts{}, err
	}
	votes, err := q.PanelVotes(ctx, panelID)
	if err != nil {
		return PanelFacts{}, fmt.Errorf("panel %s votes: %w", panelID, err)
	}
	f := PanelFacts{
		ClaimID: p.ClaimID, Decision: *p.DissentDecision, ClaimCreatorID: c.CreatorID,
		PanelReviewerIDs: make([]string, 0, len(votes)),
	}
	if c.Verdict != nil {
		f.Verdict = *c.Verdict
	}
	for _, v := range votes {
		f.PanelReviewerIDs = append(f.PanelReviewerIDs, v.ReviewerID) // ascending (PanelVotes orders by reviewer_id)
	}
	return f, nil
}

// Dissenters returns, for each closed panel of claimID that has a dissenter, the dissenter's id (panel id → user id);
// empty when there is none. For the notifier of review.arbitration_status_changed (FR-AC-5, CI-B-028 (2)): with
// arbitration.PanelArbitrations it finds the dissenter of a given case, who is asked for a statement. Read-only, no
// lock, one read on q (the caller's transaction or the pool).
func Dissenters(ctx context.Context, q reviewdb.DBTX, claimID string) (map[string]string, error) {
	rows, err := reviewdb.New(q).ClaimDissentPanels(ctx, claimID)
	if err != nil {
		return nil, fmt.Errorf("dissent panels of %s: %w", claimID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.DissentReviewerID
	}
	return out, nil
}

// Config keys read by this module (config_params, migration 0002).
const (
	KeyPanelSize     = "review.panel_size"
	KeyMinReputation = "review.min_reputation"
	KeyMinEvidence   = "review.min_evidence"
	KeyStripParams   = "lookup.strip_params" // normalises evidence links for the independence rule (CI-B-018)
	KeyObservation   = "review.provisional_observation_hours"
	KeyDissentWindow = "arbitration.dissent_window_hours"
	KeyVoteHours     = "review.vote_hours" // migration 0011, CI-B-017 (4)
)

// CompletedReviews is userID's number of completed reviews: votes cast on review panels that have closed (the count
// A2's eligibility uses, CI-A-023 (6)). For module account's switchArbitrator (FR-AC-6) through cmd/api. One read on
// q, the caller's transaction or the pool, no lock.
func CompletedReviews(ctx context.Context, q reviewdb.DBTX, userID string) (int64, error) {
	n, err := reviewdb.New(q).CompletedReviews(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("completed reviews: %w", err)
	}
	return n, nil
}

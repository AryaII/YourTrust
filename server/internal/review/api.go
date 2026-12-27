package review

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others that their api.go does not give; cmd/ fills it in.

import (
	"context"
	"errors"
	"fmt"
	"time"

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

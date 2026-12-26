package review

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others that their api.go does not give; cmd/ fills it in.

import (
	"context"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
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

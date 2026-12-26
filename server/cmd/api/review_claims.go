package main

import (
	"context"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// reviewSummaries adapts claim.LookupReader (module claim owns the claims table) to review.Summaries, so
// listAssignedReviews shows a ClaimSummary per task, with the counts of CI-C-010. It lives in cmd/ (the composition
// root), so module claim does not depend on module review. It reads on the pool, no transaction open.
type reviewSummaries struct{ r claim.LookupReader }

var _ review.Summaries = reviewSummaries{}

func (s reviewSummaries) Summaries(ctx context.Context, claimIDs []string) (map[string]oapi.ClaimSummary, error) {
	out := make(map[string]oapi.ClaimSummary, len(claimIDs))
	for start := 0; start < len(claimIDs); start += lookup.MaxBoundIDs {
		part := claimIDs[start:min(start+lookup.MaxBoundIDs, len(claimIDs))]
		items, err := s.r.Summaries(ctx, part, len(part))
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			out[it.Id] = it
		}
	}
	return out, nil
}

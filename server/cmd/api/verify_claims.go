package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// verifyClaims adapts module claim's data to bounty.VerifyClaims (getVerifyInput, CI-D-015). The title comes from
// the temporary sqlDirectory (CI-040) and the evidence hash from claim.SnapshotOn, the function getClaimEvidenceSnapshot
// uses, so the AI verifier and the evidence route compute the same hash. claim/api.go exports neither yet: CI-A-030
// asks a2 for one read-only function there. claims has no body column, so Text stays nil.
type verifyClaims struct{}

var _ bounty.VerifyClaims = verifyClaims{}

// VerifyClaim reads the title and the current evidence hash of claimID on tx (no second pool connection).
func (verifyClaims) VerifyClaim(ctx context.Context, tx pgx.Tx, claimID string) (bounty.VerifyClaim, error) {
	refs, err := sqlDirectory{}.ClaimRefs(ctx, tx, []string{claimID})
	if err != nil {
		return bounty.VerifyClaim{}, err
	}
	c, ok := refs[claimID]
	if !ok {
		return bounty.VerifyClaim{}, fmt.Errorf("claim %s of a bounty not found", claimID)
	}
	snap, err := claim.SnapshotOn(ctx, tx, claimID)
	if err != nil {
		return bounty.VerifyClaim{}, err
	}
	return bounty.VerifyClaim{Title: c.Title, EvidenceHash: snap.EvidenceHash}, nil
}

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// verifyClaims adapts module claim's data to bounty.VerifyClaims (getVerifyInput, CI-D-015). The title and the
// current evidence hash come from claim.VerifyFacts (CI-A-030 (2)), which computes the hash getClaimEvidenceSnapshot
// returns, so the AI verifier and the evidence route agree on it. claims has no body column, so Text stays nil.
type verifyClaims struct{}

var _ bounty.VerifyClaims = verifyClaims{}

// VerifyClaim reads the title and the current evidence hash of claimID on tx (no second pool connection).
func (verifyClaims) VerifyClaim(ctx context.Context, tx pgx.Tx, claimID string) (bounty.VerifyClaim, error) {
	title, hash, err := claim.VerifyFacts(ctx, tx, claimID)
	if errors.Is(err, claim.ErrNotFound) {
		return bounty.VerifyClaim{}, fmt.Errorf("claim %s of a bounty not found", claimID)
	}
	if err != nil {
		return bounty.VerifyClaim{}, err
	}
	return bounty.VerifyClaim{Title: title, EvidenceHash: hash}, nil
}

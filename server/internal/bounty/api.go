package bounty

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this
// module needs from others: Directory is filled by cmd/api so that bounty never reads the claim or user tables
// through another module's package (AGENTS.md §3).

import (
	"context"
	"errors"
)

// ClaimInfo is what a bounty needs to know about its claim.
type ClaimInfo struct {
	ID     string
	Title  string
	Domain string // yt_domain code
	Folded bool   // claims.status = 'folded' (E34: no new bounty)
}

// ErrClaimNotFound is returned by Directory.Claim when the claim does not exist.
var ErrClaimNotFound = errors.New("claim not found")

// Directory reads data owned by module B (claims, users). Until B exposes it in claim/api.go and account/api.go,
// cmd/api provides a read-only adapter (docs/contract-issues.md CI-040).
type Directory interface {
	Claim(ctx context.Context, id string) (ClaimInfo, error) // ErrClaimNotFound when absent
	Nickname(ctx context.Context, userID string) (string, error)
}

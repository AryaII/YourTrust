package bounty

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this
// module needs from others: Directory is filled by cmd/api so that bounty never reads the claim or user tables
// through another module's package (AGENTS.md §3).

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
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
//
// Both methods run on the caller's transaction tx, never on a second pool connection: a request that already holds
// a transaction connection and waits for another one can exhaust the pool. Claim must lock the claim row against
// concurrent changes (FOR SHARE), so a claim cannot be folded between the check and the commit (E34).
type Directory interface {
	Claim(ctx context.Context, tx pgx.Tx, id string) (ClaimInfo, error) // ErrClaimNotFound when absent
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
}

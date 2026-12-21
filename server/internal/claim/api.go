package claim

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others; cmd/api fills it in, so claim never reads another module's tables (AGENTS.md §3).

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// UserDirectory gives the public nickname of a user (module account owns the users table). It runs on the caller's
// transaction, never on a second pool connection (AGENTS.md §8).
type UserDirectory interface {
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
	// Nicknames returns the nicknames of userIDs; an unknown id is absent from the map.
	Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error)
}

// Votes gives the vote data of a claim to getClaim (module vote owns the votes table; cmd/api adapts vote.Reader).
// Both run on the caller's transaction, never on a second pool connection (AGENTS.md §8).
type Votes interface {
	// Stats counts the votes of claimID.
	Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error)
	// Mine returns userID's votes on claimID (like false and credibility null when there are none).
	Mine(ctx context.Context, tx pgx.Tx, claimID, userID string) (oapi.MyVotes, error)
}

// ErrNotFound is returned by Directory when the claim id names no claim.
var ErrNotFound = errors.New("claim not found")

// Info is what other modules may know about a claim before they write something that hangs off it.
type Info struct {
	ID        string
	CreatorID string
	Domain    string
	Folded    bool // status = folded: no votes, comments or evidence (E34)
}

// Directory reads claims for other modules on the caller's transaction (no second pool connection, AGENTS.md §8).
type Directory struct{}

// Claim reads the claim and locks its row FOR SHARE until tx ends: a fold that runs at the same time waits for the
// caller's write, and a write after the fold sees Folded. Unknown id → ErrNotFound. A transaction that holds this
// FOR SHARE lock must not UPDATE the same claims row later: two such transactions would deadlock upgrading their
// share locks (40P01). A caller that needs to update the row must lock it FOR NO KEY UPDATE instead.
func (Directory) Claim(ctx context.Context, tx pgx.Tx, id string) (Info, error) {
	row, err := claimdb.New(tx).GetClaimForShare(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, fmt.Errorf("claim %s: %w", id, err)
	}
	return Info{ID: row.ID, CreatorID: row.CreatorID, Domain: row.Domain, Folded: row.Status == "folded"}, nil
}

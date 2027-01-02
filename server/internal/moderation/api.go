package moderation

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrUnknownTarget is returned by Targets when a report target does not exist or the reporter cannot see it.
var ErrUnknownTarget = errors.New("report target unknown")

// Targets tells who a report target is about (tickets.subject_user_id), on the caller's transaction (never a second
// pool connection, AGENTS.md §8). The targets live in other modules (claim, bounty, account); cmd/api implements this
// with their exported functions, so this package reads none of their tables.
type Targets interface {
	// Subject returns the user the target (targetType, targetID) is about: the creator of a claim, the author of a
	// comment or evidence item, the poster of a bounty, the user itself. ErrUnknownTarget when the target does not
	// exist or reporterID cannot see it (a folded claim of someone else, and what hangs off it).
	Subject(ctx context.Context, tx pgx.Tx, targetType, targetID, reporterID string) (string, error)
}

// NoTargets is Targets when nothing is wired: every target is unknown.
type NoTargets struct{}

// Subject reports ErrUnknownTarget.
func (NoTargets) Subject(context.Context, pgx.Tx, string, string, string) (string, error) {
	return "", ErrUnknownTarget
}

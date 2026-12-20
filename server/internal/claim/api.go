package claim

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others; cmd/api fills it in, so claim never reads another module's tables (AGENTS.md §3).

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// UserDirectory gives the public nickname of a user (module account owns the users table). It runs on the caller's
// transaction, never on a second pool connection (AGENTS.md §8).
type UserDirectory interface {
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
}

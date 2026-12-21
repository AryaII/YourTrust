package account

// api.go is the only part of this package other modules may use (make lint-deps). Other modules never read the users
// table themselves (AGENTS.md §3); they get what they need here.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
)

// ErrUserNotFound is returned when the user id names no user.
var ErrUserNotFound = errors.New("user not found")

// Directory reads public user data on the caller's transaction, so a request that already holds a transaction never
// takes a second pool connection (AGENTS.md §8).
type Directory struct{}

// Nickname returns the public nickname of userID.
func (Directory) Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	u, err := accountdb.New(tx).GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("user %s: %w", userID, err)
	}
	return u.Nickname, nil
}

// Nicknames returns the public nicknames of userIDs in one read (a page of comment authors). An id that names no user
// is absent from the map.
func (Directory) Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(userIDs))
	if len(userIDs) == 0 {
		return out, nil
	}
	rows, err := accountdb.New(tx).GetNicknames(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("nicknames: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = r.Nickname
	}
	return out, nil
}

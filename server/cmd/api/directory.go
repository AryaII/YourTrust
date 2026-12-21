package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty"
)

// sqlDirectory is the temporary bounty.Directory: read-only queries on the claims and users tables, which belong
// to module B. It lives in cmd/ (the composition root) so the bounty package never reads B's tables. Replace it
// with B's claim/api.go and account/api.go once they exist (docs/contract-issues.md CI-040).
//
// Queries run on the caller's transaction (no second pool connection). The claim row is read FOR SHARE, so a
// concurrent fold waits until the publish commits or rolls back.
type sqlDirectory struct{}

var _ bounty.Directory = sqlDirectory{}

func (sqlDirectory) Claim(ctx context.Context, tx pgx.Tx, id string) (bounty.ClaimInfo, error) {
	var c bounty.ClaimInfo
	var status string
	err := tx.QueryRow(ctx, `SELECT id, title, domain::text, status FROM claims WHERE id = $1 FOR SHARE`, id).
		Scan(&c.ID, &c.Title, &c.Domain, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return bounty.ClaimInfo{}, bounty.ErrClaimNotFound
	}
	if err != nil {
		return bounty.ClaimInfo{}, fmt.Errorf("claim %s: %w", id, err)
	}
	c.Folded = status == "folded"
	return c, nil
}

func (sqlDirectory) Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	var n string
	if err := tx.QueryRow(ctx, `SELECT nickname FROM users WHERE id = $1`, userID).Scan(&n); err != nil {
		return "", fmt.Errorf("user %s: %w", userID, err)
	}
	return n, nil
}

// Taker reads users.kind and the user's score in domain (no row in user_domain_reputation → 0). No lock: a
// reputation change that commits during a take does not make the take wrong (FR-BT-3 checks it at take time).
func (sqlDirectory) Taker(ctx context.Context, tx pgx.Tx, userID, domain string) (bounty.TakerInfo, error) {
	var ti bounty.TakerInfo
	err := tx.QueryRow(ctx, `
SELECT u.kind, COALESCE(r.score, 0)::bigint
FROM users u LEFT JOIN user_domain_reputation r ON r.user_id = u.id AND r.domain = $2::yt_domain
WHERE u.id = $1`, userID, domain).Scan(&ti.Kind, &ti.Reputation)
	if err != nil {
		return bounty.TakerInfo{}, fmt.Errorf("taker %s: %w", userID, err)
	}
	return ti, nil
}

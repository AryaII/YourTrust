package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/bounty"
)

// sqlDirectory is the temporary bounty.Directory: read-only queries on the claims and users tables, which belong
// to module B. It lives in cmd/ (the composition root) so the bounty package never reads B's tables. Replace it
// with B's claim/api.go and account/api.go once they exist (docs/contract-issues.md CI-040).
type sqlDirectory struct{ pool *pgxpool.Pool }

var _ bounty.Directory = sqlDirectory{}

func (d sqlDirectory) Claim(ctx context.Context, id string) (bounty.ClaimInfo, error) {
	var c bounty.ClaimInfo
	var status string
	err := d.pool.QueryRow(ctx, `SELECT id, title, domain::text, status FROM claims WHERE id = $1`, id).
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

func (d sqlDirectory) Nickname(ctx context.Context, userID string) (string, error) {
	var n string
	if err := d.pool.QueryRow(ctx, `SELECT nickname FROM users WHERE id = $1`, userID).Scan(&n); err != nil {
		return "", fmt.Errorf("user %s: %w", userID, err)
	}
	return n, nil
}

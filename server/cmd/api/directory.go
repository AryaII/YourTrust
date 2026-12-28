package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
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

// ClaimRefs reads id, title and domain of ids in one query, without a lock (the bounty hall; a read-only transaction
// cannot take FOR SHARE).
func (sqlDirectory) ClaimRefs(ctx context.Context, tx pgx.Tx, ids []string) (map[string]bounty.ClaimInfo, error) {
	out := make(map[string]bounty.ClaimInfo, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, title, domain::text FROM claims WHERE id = ANY($1::bpchar[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("claim refs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c bounty.ClaimInfo
		if err := rows.Scan(&c.ID, &c.Title, &c.Domain); err != nil {
			return nil, fmt.Errorf("claim refs: %w", err)
		}
		out[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim refs: %w", err)
	}
	return out, nil
}

// Nicknames delegates to module B's account.Directory (one read on the caller's transaction).
func (sqlDirectory) Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error) {
	return account.Directory{}.Nicknames(ctx, tx, userIDs)
}

// DomainClaimIDs reads the ids of every claim in domain (idx_claims_domain). Unbounded: CI-A-011.
func (sqlDirectory) DomainClaimIDs(ctx context.Context, tx pgx.Tx, domain string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM claims WHERE domain = $1::yt_domain`, domain)
	if err != nil {
		return nil, fmt.Errorf("domain claims: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("domain claims: %w", err)
	}
	return ids, nil
}

// FavouriteID delegates to module claim's claim.FavouriteID (one indexed read on the caller's transaction).
func (sqlDirectory) FavouriteID(ctx context.Context, tx pgx.Tx, userID, bountyID string) (*string, error) {
	return claim.FavouriteID(ctx, tx, userID, claim.FavouriteBounty, bountyID)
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

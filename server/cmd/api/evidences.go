package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// sqlEvidences is ledger.Evidences for tipEvidence (FR-CL-6): one read-only query on module claim's evidences table.
// It lives in cmd/ (the composition root) so the ledger package never reads B's tables; replace it with a function
// of claim/api.go once B exports one (CI-A-016, same pattern as sqlDirectory, CI-040).
//
// The query runs on the caller's transaction (no second pool connection, AGENTS.md §8). No row lock: an evidence's
// author never changes and evidences are never deleted; the tips row's foreign key holds the evidence until commit.
type sqlEvidences struct{}

var _ ledger.Evidences = sqlEvidences{}

func (sqlEvidences) Author(ctx context.Context, tx pgx.Tx, evidenceID string) (string, error) {
	var author string
	err := tx.QueryRow(ctx, `SELECT author_id FROM evidences WHERE id = $1`, evidenceID).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ledger.ErrEvidenceNotFound
	}
	if err != nil {
		return "", fmt.Errorf("evidence %s: %w", evidenceID, err)
	}
	return author, nil
}

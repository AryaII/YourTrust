// Package adapters holds the temporary read-only adapters that give module ledger (A) what module claim (B) stores,
// shared by cmd/api and cmd/worker. They live under cmd/ (the composition root) so the ledger package never reads B's
// tables (AGENTS.md §3, the same pattern as sqlDirectory, CI-040). Replace each with a function of claim/api.go once
// B exports one.
package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger"
)

// Evidences is ledger.Evidences on module claim's evidences, claims and users tables. Every query runs on the
// caller's transaction (no second pool connection, AGENTS.md §8).
type Evidences struct{}

var _ ledger.Evidences = Evidences{}

// ForTip reads what tipEvidence checks (CI-A-016 (4)) and locks the evidence row, its claim row and the author's user
// row FOR SHARE until the transaction ends: a fold or a ban that commits after this read waits for the tip to commit,
// so it can never slip in between the check and the posting. FOR SHARE (not FOR UPDATE): concurrent tips of one
// evidence do not wait for each other. The rows are locked in the order evidence, claim, user (the join order with
// the evidence fetched by primary key); a fold or ban that writes more than one of these rows should lock them in the
// same order.
func (Evidences) ForTip(ctx context.Context, tx pgx.Tx, evidenceID string) (ledger.EvidenceFacts, error) {
	var f ledger.EvidenceFacts
	var evStatus, claimStatus, userStatus, userKind string
	err := tx.QueryRow(ctx, `
		SELECT e.author_id, e.status, c.status, u.status, u.kind
		FROM evidences e
		JOIN claims c ON c.id = e.claim_id
		JOIN users u ON u.id = e.author_id
		WHERE e.id = $1
		FOR SHARE OF e, c, u`, evidenceID).Scan(&f.AuthorID, &evStatus, &claimStatus, &userStatus, &userKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.EvidenceFacts{}, ledger.ErrEvidenceNotFound
	}
	if err != nil {
		return ledger.EvidenceFacts{}, fmt.Errorf("evidence %s: %w", evidenceID, err)
	}
	f.EvidenceFolded = evStatus == "folded"
	f.ClaimFolded = claimStatus == "folded"
	f.AuthorBanned = userStatus == "banned"
	f.AuthorAI = userKind == "ai"
	return f, nil
}

// Authors returns evidence id → author id for the reconciliation's receiver check (CI-A-019 (2)); an unknown id is
// absent from the map. One query, no lock (the reconciliation reads a REPEATABLE READ snapshot).
func (Evidences) Authors(ctx context.Context, tx pgx.Tx, evidenceIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(evidenceIDs))
	if len(evidenceIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, author_id FROM evidences WHERE id = ANY($1::bpchar[])`, evidenceIDs)
	if err != nil {
		return nil, fmt.Errorf("evidence authors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, author string
		if err := rows.Scan(&id, &author); err != nil {
			return nil, fmt.Errorf("evidence authors: %w", err)
		}
		out[id] = author
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("evidence authors: %w", err)
	}
	return out, nil
}

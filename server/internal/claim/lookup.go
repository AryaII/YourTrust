package claim

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// LookupReader gives module lookup the claims and bindings lookupClaims needs (FR-PL-1); this module owns the claims
// and claim_sources tables, so lookup never reads them itself. cmd/api passes it as lookup.Deps.Claims. Every method
// uses one pool connection and holds no transaction while it waits for another.
type LookupReader struct {
	Pool   *pgxpool.Pool
	Counts SummaryCounts // sources_count, recent_participants, recent_evidence of every summary (CI-C-010)
}

var _ lookup.Claims = LookupReader{}

// BoundClaimIDs implements lookup.Claims.
func (r LookupReader) BoundClaimIDs(ctx context.Context, urlHash string) ([]string, error) {
	ids, err := claimdb.New(r.Pool).BoundClaimIDs(ctx, claimdb.BoundClaimIDsParams{UrlHash: urlHash, Lim: lookup.MaxBoundIDs})
	if err != nil {
		return nil, fmt.Errorf("lookup: bound claims: %w", err)
	}
	return ids, nil
}

// Summaries implements lookup.Claims.
func (r LookupReader) Summaries(ctx context.Context, ids []string, limit int) ([]oapi.ClaimSummary, error) {
	if len(ids) == 0 || limit < 1 {
		return nil, nil
	}
	rows, err := claimdb.New(r.Pool).ClaimSummariesByIDs(ctx, claimdb.ClaimSummariesByIDsParams{Ids: ids, Lim: int32(min(limit, lookup.MaxBoundIDs))}) //nolint:gosec // bounded above
	if err != nil {
		return nil, fmt.Errorf("lookup: claim summaries: %w", err)
	}
	out := make([]oapi.ClaimSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, summary(claimdb.InsertClaimRow(row)))
	}
	if err := r.Counts.Fill(ctx, out); err != nil {
		return nil, fmt.Errorf("lookup: %w", err)
	}
	return out, nil
}

// Similar implements lookup.Claims. It runs in one read-only transaction so the similarity threshold set for `%`
// stays transaction-local and never leaks to the next user of the pooled connection.
func (r LookupReader) Similar(ctx context.Context, q lookup.SimilarQuery) ([]lookup.Candidate, error) {
	texts := make([]string, 0, len(q.TitleChunks)+len(q.SnippetChunks))
	texts = append(append(texts, q.TitleChunks...), q.SnippetChunks...)
	if len(texts) == 0 || q.Limit < 1 {
		return nil, nil
	}
	if q.Threshold <= 0 || q.Threshold > 1 {
		return nil, fmt.Errorf("lookup: similarity threshold %v out of (0, 1]", q.Threshold)
	}
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("lookup: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	db := claimdb.New(tx)
	if err := db.SetSimilarityThreshold(ctx, strconv.FormatFloat(q.Threshold, 'f', -1, 64)); err != nil {
		return nil, fmt.Errorf("lookup: threshold: %w", err)
	}
	rows, err := db.SimilarClaims(ctx, claimdb.SimilarClaimsParams{
		TitleChunks: int64(len(q.TitleChunks)), Texts: texts, Lim: int32(min(q.Limit, lookup.MaxBoundIDs)), //nolint:gosec // bounded
	})
	if err != nil {
		return nil, fmt.Errorf("lookup: similar claims: %w", err)
	}
	out := make([]lookup.Candidate, 0, len(rows))
	for _, row := range rows {
		basis := lookup.BasisSnippet
		if row.ByTitle {
			basis = lookup.BasisTitle
		}
		out = append(out, lookup.Candidate{
			Claim: summary(claimdb.InsertClaimRow{
				ID: row.ID, Title: row.Title, Domain: row.Domain, Status: row.Status, VerdictState: row.VerdictState,
				Verdict: row.Verdict, VoteCount: row.VoteCount, EvidenceCount: row.EvidenceCount,
				CommentCount: row.CommentCount, HotScore: row.HotScore, LastActivityAt: row.LastActivityAt,
				CreatedAt: row.CreatedAt,
			}),
			Similarity: row.Similarity, Basis: basis,
		})
	}
	if err := tx.Commit(ctx); err != nil { // end the read before Fill takes a connection (AGENTS.md §8)
		return nil, fmt.Errorf("lookup: commit: %w", err)
	}
	items := make([]oapi.ClaimSummary, len(out))
	for i := range out {
		items[i] = out[i].Claim
	}
	if err := r.Counts.Fill(ctx, items); err != nil {
		return nil, fmt.Errorf("lookup: %w", err)
	}
	for i := range out {
		out[i].Claim = items[i]
	}
	return out, nil
}

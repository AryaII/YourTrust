package claim

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// SearchQuery is one validated keyword search (FR-CL-2).
type SearchQuery struct {
	Q         string  // trimmed keyword; "" lists the newest claims
	Domain    *string // yt_domain code, nil = every domain
	Page      int     // 1-based
	PageSize  int     // 1–50
	Threshold float64 // config_params lookup.similarity_threshold
}

// SearchResult is one page of claims and the number of matches.
type SearchResult struct {
	Items []oapi.ClaimSummary
	Total int64
}

// Searcher answers keyword searches. The PostgreSQL pg_trgm searcher is the M2 path; Elasticsearch (P1) will be a
// second implementation in front of it (E36).
type Searcher interface {
	Search(ctx context.Context, q SearchQuery) (SearchResult, error)
}

// FallbackSearcher asks Primary and, when it is absent or fails, Fallback (E36: ES not deployed or down → pg_trgm,
// sorted by similarity, the page still answers).
type FallbackSearcher struct {
	Primary  Searcher // nil until Elasticsearch exists
	Fallback Searcher
	Log      *slog.Logger
}

// Search implements Searcher.
func (f FallbackSearcher) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	if f.Primary != nil {
		r, err := f.Primary.Search(ctx, q)
		if err == nil {
			return r, nil
		}
		if f.Log != nil {
			f.Log.WarnContext(ctx, "claim search: primary failed, using PostgreSQL", "err", err.Error())
		}
	}
	return f.Fallback.Search(ctx, q)
}

// PGSearcher searches the claims table with pg_trgm (idx_claims_title_trgm).
type PGSearcher struct {
	Pool *pgxpool.Pool
}

// likeEscaper escapes the LIKE metacharacters of a keyword (backslash is PostgreSQL's default LIKE escape).
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Search implements Searcher. It runs in one read-only transaction on one connection: the similarity threshold is
// set transaction-locally, so it cannot leak to another request that later uses the same pooled connection.
// Total counts every match, also beyond MaxSearchDepth.
func (s PGSearcher) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	var res SearchResult
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > MaxPageSize || q.Page*q.PageSize > MaxSearchDepth {
		return res, fmt.Errorf("search: page %d × %d out of range", q.Page, q.PageSize)
	}
	off, lim := int32((q.Page-1)*q.PageSize), int32(q.PageSize) //nolint:gosec // both <= MaxSearchDepth, checked above
	// REPEATABLE READ: the page and its count read one snapshot, so total and has_more agree with items even while
	// claims are created or folded.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return res, fmt.Errorf("search: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	db := claimdb.New(tx)

	if q.Q == "" {
		rows, err := db.LatestClaims(ctx, claimdb.LatestClaimsParams{Domain: q.Domain, Off: off, Lim: lim})
		if err != nil {
			return res, fmt.Errorf("search: latest: %w", err)
		}
		for _, r := range rows {
			res.Items = append(res.Items, summary(claimdb.InsertClaimRow(r)))
		}
		if res.Total, err = db.CountLatestClaims(ctx, q.Domain); err != nil {
			return res, fmt.Errorf("search: count latest: %w", err)
		}
		return res, nil
	}

	if err := db.SetSimilarityThreshold(ctx, strconv.FormatFloat(q.Threshold, 'f', -1, 64)); err != nil {
		return res, fmt.Errorf("search: threshold: %w", err)
	}
	pattern := likeEscaper.Replace(q.Q)
	rows, err := db.SearchClaims(ctx, claimdb.SearchClaimsParams{Domain: q.Domain, Pattern: pattern, Q: q.Q, Off: off, Lim: lim})
	if err != nil {
		return res, fmt.Errorf("search: %w", err)
	}
	for _, r := range rows {
		res.Items = append(res.Items, summary(claimdb.InsertClaimRow(r)))
	}
	if res.Total, err = db.CountSearchClaims(ctx, claimdb.CountSearchClaimsParams{Domain: q.Domain, Pattern: pattern, Q: q.Q}); err != nil {
		return res, fmt.Errorf("search: count: %w", err)
	}
	return res, nil
}

// summary maps a claims row to the API ClaimSummary.
func summary(r claimdb.InsertClaimRow) oapi.ClaimSummary {
	hs := float32(r.HotScore)
	la := r.LastActivityAt.UTC()
	s := oapi.ClaimSummary{
		Id: r.ID, Title: r.Title, Domain: oapi.Domain(r.Domain), Status: oapi.ClaimSummaryStatus(r.Status),
		VerdictState: oapi.ClaimSummaryVerdictState(r.VerdictState), VoteCount: int(r.VoteCount),
		EvidenceCount: int(r.EvidenceCount), CommentCount: int(r.CommentCount), HotScore: &hs,
		LastActivityAt: &la, CreatedAt: r.CreatedAt.UTC(),
	}
	if r.Verdict != nil {
		v := oapi.ClaimSummaryVerdict(*r.Verdict)
		s.Verdict = &v
	}
	return s
}

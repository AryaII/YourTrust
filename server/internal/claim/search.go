package claim

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// SearchQuery is one validated keyword search (FR-CL-2).
type SearchQuery struct {
	Q         string   // trimmed keyword; "" lists the newest claims
	Domain    *string  // yt_domain code, nil = every domain
	Page      int      // 1-based
	PageSize  int      // 1–50
	Threshold float64  // config_params lookup.similarity_threshold
	States    []string // verdict_filter as verdict_state values (VerdictStates); nil = every state
}

// VerdictStates maps a verdict_filter value (CI-C-010 (1)) to the verdict_state values it lists: open = no verdict or
// in review, provisional, final. ok is false for any other value.
func VerdictStates(filter string) (states []string, ok bool) {
	switch filter {
	case "open":
		return []string{"no_verdict", "in_review"}, true
	case "provisional":
		return []string{"provisional"}, true
	case "final":
		return []string{"final"}, true
	}
	return nil, false
}

// inStates reports whether state is one of states (nil = every state).
func inStates(states []string, state string) bool {
	if states == nil {
		return true
	}
	for _, s := range states {
		if s == state {
			return true
		}
	}
	return false
}

// SearchResult is one page of claims and the number of matches.
type SearchResult struct {
	Items []oapi.ClaimSummary
	Total int64
}

// Searcher answers keyword searches. ESSearcher (es.go, NFR-ES) is the primary; the PostgreSQL pg_trgm searcher is
// the fallback when ES is not configured or fails (E36).
type Searcher interface {
	Search(ctx context.Context, q SearchQuery) (SearchResult, error)
}

// FallbackSearcher asks Primary and, when it is absent or fails, Fallback (E36: ES not deployed or down → pg_trgm,
// sorted by similarity, the page still answers). Primary answering ErrSearchNotApplicable goes to Fallback silently.
// With a Breaker, a failure of Primary sends the next requests straight to Fallback for Breaker.Cooldown, so an ES
// that hangs costs one timeout per cooldown instead of one per request.
type FallbackSearcher struct {
	Primary  Searcher // nil: PostgreSQL only
	Fallback Searcher
	Log      *slog.Logger
	Breaker  *Breaker // optional
}

// Search implements Searcher.
func (f FallbackSearcher) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	if f.Primary != nil && f.Breaker.allow() {
		r, err := f.Primary.Search(ctx, q)
		if err == nil {
			return r, nil
		}
		if ctx.Err() != nil {
			// the caller went away (a cancelled request): not ES's fault, and nobody waits for a fallback
			return SearchResult{}, ctx.Err()
		}
		if errors.Is(err, ErrSearchDatabase) {
			if f.Log != nil {
				f.Log.WarnContext(ctx, "claim search: reading the rows failed, trying pg_trgm", "err", err.Error())
			}
		} else if !errors.Is(err, ErrSearchNotApplicable) {
			f.Breaker.trip()
			if f.Log != nil {
				f.Log.WarnContext(ctx, "claim search: primary failed, using PostgreSQL", "err", err.Error())
			}
		}
	}
	return f.Fallback.Search(ctx, q)
}

// DefaultSearchCooldown is how long searches skip Elasticsearch after it failed.
const DefaultSearchCooldown = 10 * time.Second

// Breaker skips the primary searcher for Cooldown after a failure; a nil *Breaker always allows. It only chooses
// which searcher answers, so a race between two requests at the edge of the window is harmless.
type Breaker struct {
	Clock    clock.Clock
	Cooldown time.Duration // 0 = DefaultSearchCooldown
	until    atomic.Int64  // unix nanoseconds; the primary is skipped while now < until
}

func (b *Breaker) allow() bool {
	return b == nil || b.Clock.Now().UnixNano() >= b.until.Load()
}

func (b *Breaker) trip() {
	if b == nil {
		return
	}
	cd := b.Cooldown
	if cd <= 0 {
		cd = DefaultSearchCooldown
	}
	b.until.Store(b.Clock.Now().Add(cd).UnixNano())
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
		rows, err := db.LatestClaims(ctx, claimdb.LatestClaimsParams{Domain: q.Domain, States: q.States, Off: off, Lim: lim})
		if err != nil {
			return res, fmt.Errorf("search: latest: %w", err)
		}
		for _, r := range rows {
			res.Items = append(res.Items, summary(claimdb.InsertClaimRow(r)))
		}
		if res.Total, err = db.CountLatestClaims(ctx, claimdb.CountLatestClaimsParams{Domain: q.Domain, States: q.States}); err != nil {
			return res, fmt.Errorf("search: count latest: %w", err)
		}
		return res, nil
	}

	if err := db.SetSimilarityThreshold(ctx, strconv.FormatFloat(q.Threshold, 'f', -1, 64)); err != nil {
		return res, fmt.Errorf("search: threshold: %w", err)
	}
	pattern := likeEscaper.Replace(q.Q)
	rows, err := db.SearchClaims(ctx, claimdb.SearchClaimsParams{Domain: q.Domain, States: q.States, Pattern: pattern, Q: q.Q, Off: off, Lim: lim})
	if err != nil {
		return res, fmt.Errorf("search: %w", err)
	}
	for _, r := range rows {
		res.Items = append(res.Items, summary(claimdb.InsertClaimRow(r)))
	}
	if res.Total, err = db.CountSearchClaims(ctx, claimdb.CountSearchClaimsParams{Domain: q.Domain, States: q.States, Pattern: pattern, Q: q.Q}); err != nil {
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

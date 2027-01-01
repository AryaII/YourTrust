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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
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
//
// The fallback must not be able to take the pool (CI-O-016): with a keyword, Fallback runs at most cap(Gate) at a
// time (a request that finds the gate full gets ErrSearchBusy at once, it does not queue), and each run has Timeout
// for waiting for a connection and its statements together (PGSearcher also bounds each statement in PostgreSQL).
// Only a failure of Elasticsearch itself opens the breaker or falls back: a failed reading of the rows of the hits
// (ErrSearchDatabase) is the database failing, and pg_trgm would only ask that database for more; it is returned.
// The newest claims (no keyword) are an index scan, not the fallback, and pass without the gate.
type FallbackSearcher struct {
	Primary  Searcher // nil: PostgreSQL only
	Fallback Searcher
	Log      *slog.Logger
	Breaker  *Breaker      // optional
	Gate     chan struct{} // optional (NewFallbackGate); nil = no bound
	Timeout  time.Duration // one keyword search in Fallback; 0 = DefaultFallbackTimeout
}

// MaxFallbackSearches is how many keyword searches of one process may run in PostgreSQL at one time (CI-O-016): far
// below the pool (24 connections in the load test), so the other routes still find a connection while every search
// goes to pg_trgm. A pg_trgm search of a two-character word reads every claim (about 0.4 s at 170 000 claims).
const MaxFallbackSearches = 4

// DefaultFallbackTimeout bounds one keyword search in the fallback: waiting for a connection and its statements.
const DefaultFallbackTimeout = 2 * time.Second

// ErrSearchBusy: the fallback is at its bound, or a fallback search (or the row reading of an ES search) ran out of
// time (CI-O-016). 503 SERVICE_UNAVAILABLE with Retry-After: 1 (CI-B-035 (1)): the server cannot take the search
// now, this user is not asking too often; 429 RATE_LIMITED is the rate limit only.
var ErrSearchBusy = yterr.ErrUnavailable.WithHeader("Retry-After", "1")

// NewFallbackGate returns the gate of FallbackSearcher with room for n searches.
func NewFallbackGate(n int) chan struct{} { return make(chan struct{}, n) }

// Search implements Searcher.
func (f FallbackSearcher) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	if f.Primary != nil && f.Breaker.allow() {
		r, err := f.Primary.Search(ctx, q)
		switch {
		case err == nil:
			return r, nil
		case ctx.Err() != nil:
			// the caller went away (a cancelled request): not ES's fault, and nobody waits for a fallback
			return SearchResult{}, ctx.Err()
		case errors.Is(err, ErrSearchDatabase):
			// ES answered; PostgreSQL did not. Neither the breaker nor pg_trgm (more work for the same database).
			if f.Log != nil {
				f.Log.WarnContext(ctx, "claim search: reading the rows of the hits failed", "err", err.Error())
			}
			if errors.Is(err, context.DeadlineExceeded) { // the pool was busy: the same answer as a full fallback
				return SearchResult{}, ErrSearchBusy.Wrap(err)
			}
			return SearchResult{}, err
		case errors.Is(err, ErrSearchNotApplicable):
		default:
			f.Breaker.trip()
			if f.Log != nil {
				f.Log.WarnContext(ctx, "claim search: primary failed, using PostgreSQL", "err", err.Error())
			}
		}
	}
	if q.Q == "" {
		return f.Fallback.Search(ctx, q)
	}
	return f.fallback(ctx, q)
}

// fallback runs one keyword search in Fallback inside the gate and the timeout.
func (f FallbackSearcher) fallback(ctx context.Context, q SearchQuery) (SearchResult, error) {
	if f.Gate != nil {
		select {
		case f.Gate <- struct{}{}:
			defer func() { <-f.Gate }()
		default:
			return SearchResult{}, ErrSearchBusy
		}
	}
	to := f.Timeout
	if to <= 0 {
		to = DefaultFallbackTimeout
	}
	fctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	r, err := f.Fallback.Search(fctx, q)
	if err != nil && ctx.Err() == nil && (fctx.Err() != nil || queryCanceled(err)) {
		return SearchResult{}, ErrSearchBusy.Wrap(err)
	}
	return r, err
}

// queryCanceled reports whether PostgreSQL cancelled the statement (57014 query_canceled: statement_timeout).
func queryCanceled(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014"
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
	// StatementTimeout bounds each statement of a keyword search in PostgreSQL (statement_timeout, transaction-local);
	// 0 = DefaultFallbackStatementTimeout.
	StatementTimeout time.Duration
	// beforeSearch, when set, runs on the search's transaction before SearchClaims (tests: a slow statement).
	beforeSearch func(ctx context.Context, tx pgx.Tx) error
}

// DefaultFallbackStatementTimeout bounds one statement of a keyword search in PostgreSQL (CI-O-016).
const DefaultFallbackStatementTimeout = time.Second

// rollbackTimeout bounds the rollback of a search transaction, which runs even after the search's context ended.
const rollbackTimeout = 500 * time.Millisecond

// likeEscaper escapes the LIKE metacharacters of a keyword (backslash is PostgreSQL's default LIKE escape).
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Search implements Searcher. It runs in one read-only transaction on one connection: the similarity threshold and
// the statement timeout are set transaction-locally, so they cannot leak to another request that later uses the same
// pooled connection. Total counts every match, also beyond MaxSearchDepth; with a keyword it comes with the page
// (SearchClaims' count(*) OVER ()), and only a page beyond the last match asks CountSearchClaims.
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
	defer func() {
		// not on ctx: after a timeout a rollback on the expired ctx fails and the pool drops the connection
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rctx)
	}()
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

	st := s.StatementTimeout
	if st <= 0 {
		st = DefaultFallbackStatementTimeout
	}
	if err := db.SetStatementTimeout(ctx, strconv.FormatInt(max(st.Milliseconds(), 1), 10)); err != nil {
		return res, fmt.Errorf("search: statement timeout: %w", err)
	}
	if err := db.SetSimilarityThreshold(ctx, strconv.FormatFloat(q.Threshold, 'f', -1, 64)); err != nil {
		return res, fmt.Errorf("search: threshold: %w", err)
	}
	if s.beforeSearch != nil {
		if err := s.beforeSearch(ctx, tx); err != nil {
			return res, fmt.Errorf("search: %w", err)
		}
	}
	pattern := likeEscaper.Replace(q.Q)
	rows, err := db.SearchClaims(ctx, claimdb.SearchClaimsParams{Domain: q.Domain, States: q.States, Pattern: pattern, Q: q.Q, Off: off, Lim: lim})
	if err != nil {
		return res, fmt.Errorf("search: %w", err)
	}
	for _, r := range rows {
		res.Items = append(res.Items, summary(searchRow(r)))
		res.Total = r.Total
	}
	if len(rows) == 0 && off > 0 { // beyond the last match: no row carries the count
		if res.Total, err = db.CountSearchClaims(ctx, claimdb.CountSearchClaimsParams{Domain: q.Domain, States: q.States, Pattern: pattern, Q: q.Q}); err != nil {
			return res, fmt.Errorf("search: count: %w", err)
		}
	}
	return res, nil
}

// searchRow is a SearchClaims row without its total.
func searchRow(r claimdb.SearchClaimsRow) claimdb.InsertClaimRow {
	return claimdb.InsertClaimRow{
		ID: r.ID, Title: r.Title, Domain: r.Domain, Status: r.Status, VerdictState: r.VerdictState, Verdict: r.Verdict,
		VoteCount: r.VoteCount, EvidenceCount: r.EvidenceCount, CommentCount: r.CommentCount, HotScore: r.HotScore,
		LastActivityAt: r.LastActivityAt, CreatedAt: r.CreatedAt,
	}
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

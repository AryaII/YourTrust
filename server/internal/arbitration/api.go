package arbitration

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others (Bounties, Reviews, Users, Tickets, Arbitrators, Claims): cmd/ fills them, so arbitration never
// reads or writes another module's tables (AGENTS.md §3, the CI-040 pattern). The one exception to "cmd/ fills them"
// is two read-only functions of module bounty's api.go (ArbitratedPostedBy, ClaimIDsOf; both modules are agent A's):
// PendingCounts below is called by module account, which cannot hand this module an adapter, and needs the poster of
// a kind=bounty case, which only module bounty knows.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// ForBounty returns the id of the arbitration of bountyID, "" when it has none (BountyDetail.arbitration_id; module
// bounty reads it through its own Arbitrations interface, which cmd/api fills with this function). Read-only, on the
// caller's transaction tx: it never takes a second pool connection (AGENTS.md §8).
func ForBounty(ctx context.Context, tx pgx.Tx, bountyID string) (string, error) {
	if !ids.ValidULID(bountyID) {
		return "", nil
	}
	id, err := arbitrationdb.New(tx).ArbitrationIDForBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("arbitration for bounty: %w", err)
	}
	return id, nil
}

// MediatedRatios returns, for each id of bountyIDs whose arbitration closed by an accepted mediation (outcome mediated,
// B16), the ratio of the accepted round (70, 60 or 50, % of the reward to the taker); other ids are absent. For the
// reconciliation (cmd/worker/reconcile), which rebuilds P-MEDIATE from it. Read-only, on the caller's transaction tx
// (AGENTS.md §8).
func MediatedRatios(ctx context.Context, tx pgx.Tx, bountyIDs []string) (map[string]int64, error) {
	out := map[string]int64{}
	if len(bountyIDs) == 0 {
		return out, nil
	}
	rows, err := arbitrationdb.New(tx).MediatedRatios(ctx, bountyIDs)
	if err != nil {
		return nil, fmt.Errorf("mediated ratios: %w", err)
	}
	for _, r := range rows {
		out[r.BountyID] = int64(r.Ratio)
	}
	return out, nil
}

// BountyParties is what this module knows about the bounty of a kind=bounty arbitration.
type BountyParties struct {
	BountyID         string
	ClaimID          string // the arbitrators' reputation is counted in this claim's domain (A2)
	PosterID         string // the respondent
	TakerID          string // the applicant
	CompensationHold int64  // frozen at publish (B1); copied into arbitrations.compensation_hold at A1
}

// ErrBountyNotFound: Bounties.Parties was given an id that names no bounty, or a bounty without a taker.
var ErrBountyNotFound = errors.New("bounty not found")

// Bounties is the bounty state machine as this module drives it (module bounty's ArbitrationSide, adapted in
// cmd/api). Both methods run on the caller's transaction and never take a second pool connection (AGENTS.md §8).
type Bounties interface {
	// RequestArbitration is B13: it locks the bounty row until tx ends, checks that callerID is the taker of a
	// mode=human bounty (else 403 FORBIDDEN; unknown id 404 NOT_FOUND) and moves it rejected → arbitrating (else 409
	// ILLEGAL_STATE_TRANSITION) with its bounty_events row and its outbox row. No points move. Errors are the
	// platform errors of those answers, returned as they are.
	RequestArbitration(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (BountyParties, error)
	// Parties reads the poster, the taker and the hold of bountyID without a lock (ErrBountyNotFound when absent).
	Parties(ctx context.Context, tx pgx.Tx, bountyID string) (BountyParties, error)
	// CloseArbitration is the bounty side of a closed case (B14–B16): it locks the bounty row and applies the outcome
	// with its bounty_events and outbox rows: OutcomePoster → B15 (P-REFUND + P-RELEASE), OutcomeTaker → B14 (P-SETTLE
	// + P-COMPENSATE of the whole hold, shared as c says), OutcomeMediated → B16 (P-MEDIATE by c.Ratio + P-RELEASE).
	// It returns the split P-COMPENSATE paid (outcome taker; the zero BountyPaid otherwise). From any state but
	// arbitrating it answers 409 ILLEGAL_STATE_TRANSITION. Lock order: the caller holds the arbitration row first.
	CloseArbitration(ctx context.Context, tx pgx.Tx, bountyID string, c BountyClose, now time.Time) (BountyPaid, error)
}

// BountyPaid is what P-COMPENSATE paid out of the hold (B14; docs/conventions.md §3): Taker to the taker, Each to each
// of the three active arbitrators, Platform to platform_income; Taker + 3×Each + Platform = Hold. The case records it
// (arbitrations.compensation and compensation_taker, arbitration_members.compensation; CI-A-024).
type BountyPaid struct {
	Hold, Taker, Each, Platform int64
}

// CompensationSplit is the split of P-COMPENSATE recorded for one bounty's case closed for the taker (B14).
type CompensationSplit struct {
	Compensation int64 // arbitrations.compensation: the whole hold paid
	Taker        int64 // arbitrations.compensation_taker
	Arbitrators  int64 // Σ arbitration_members.compensation of the case (recused seats hold 0)
}

// Platform is the platform's part: what the taker and the arbitrators did not get (migration 0013). Negative only when
// a row was changed by hand; the reconciliation reports that.
func (c CompensationSplit) Platform() int64 { return c.Compensation - c.Taker - c.Arbitrators }

// CompensationSplits returns, for each id of bountyIDs whose kind=bounty case closed for the taker (B14), the split of
// P-COMPENSATE the case recorded; other ids are absent. With MemberCompensations it lets the reconciliation
// (cmd/worker/reconcile) rebuild P-COMPENSATE without reading the ledger (CI-A-024). Read-only, on the caller's
// transaction tx (AGENTS.md §8).
func CompensationSplits(ctx context.Context, tx pgx.Tx, bountyIDs []string) (map[string]CompensationSplit, error) {
	out := map[string]CompensationSplit{}
	if len(bountyIDs) == 0 {
		return out, nil
	}
	rows, err := arbitrationdb.New(tx).CompensationSplits(ctx, bountyIDs)
	if err != nil {
		return nil, fmt.Errorf("compensation splits: %w", err)
	}
	for _, r := range rows {
		out[r.BountyID] = CompensationSplit{Compensation: r.Compensation, Taker: r.CompensationTaker, Arbitrators: r.CompensationArbitrators}
	}
	return out, nil
}

// MemberCompensations returns, for each user of userIDs (nil = every user) who sat on a kind=bounty case closed for the
// taker and was paid by its P-COMPENSATE, the sum of those parts (arbitration_members.compensation); users paid
// nothing are absent. Read-only, on the caller's transaction tx (AGENTS.md §8).
func MemberCompensations(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]int64, error) {
	rows, err := arbitrationdb.New(tx).MemberCompensations(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("member compensations: %w", err)
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.ArbitratorID] = r.Compensation
	}
	return out, nil
}

// BountyClose is a closed case as module bounty applies it.
type BountyClose struct {
	Outcome string // OutcomeTaker | OutcomePoster | OutcomeMediated
	// Outcome mediated only (P-MEDIATE, docs/conventions.md §3): the ratio of the accepted round, % of the reward to
	// the taker (70, 60, 50).
	Ratio int64
	// Outcome taker only (P-COMPENSATE, docs/conventions.md §3): the three active arbitrators, who share the
	// compensation whether they voted or not (A3d, CI-019), and the percentages in force at payout.
	Arbitrators [3]string
	Pay         CompensationConfig
}

// CompensationConfig is the percentages of P-COMPENSATE in force now (config_params arbitration.compensation_pct_*),
// read before the transaction opens (AGENTS.md §8).
type CompensationConfig struct {
	PctTaker       int64 // arbitration.compensation_pct_taker (10)
	PctArbitrators int64 // arbitration.compensation_pct_arbitrators (9, shared by the three)
	// err: the percentages could not be read. It surfaces only when a case closes for the taker, so a broken
	// parameter never turns a replay, a 403 or a vote that does not pay into a 500 (review finding 2).
	err error
}

// ArbitratorFilter selects the users who may be drawn as arbitrators of one case (A2, and the replacement of A8).
type ArbitratorFilter struct {
	ClaimID       string   // the reputation is counted in this claim's domain
	MinReputation int64    // config_params arbitration.min_reputation (80)
	MinReviews    int64    // config_params arbitration.min_reviews (5): review votes cast
	Exclude       []string // the parties and every member of the case so far (recused ones included); sorted
}

// Arbitrators reads arbitrator eligibility, which lives in module B's tables (users, user_domain_reputation,
// review_votes, claims). cmd/ fills it with a read-only adapter until B exports its own (brief, M7 batch).
type Arbitrators interface {
	// Eligible returns, in ascending id order, the human accounts in good standing (status normal) with the reviewer
	// and the arbitrator switch on, a reputation of at least MinReputation in the claim's domain and at least
	// MinReviews review votes cast, minus Exclude. It runs on the caller's transaction (AGENTS.md §8).
	Eligible(ctx context.Context, tx pgx.Tx, f ArbitratorFilter) ([]string, error)
}

// Claims reads claim data owned by module B (claim). It runs on the caller's transaction, without a lock (a read-only
// transaction may call it).
type Claims interface {
	// Titles returns the title of each id of claimIDs that names a claim; absent ids are left out of the map.
	Titles(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]string, error)
}

// Pending is what UserMe shows of the caller's arbitrations (CI-C-017 (5)): pending_as_arbitrator, pending_as_party,
// and their sum pending_arbitrations (Total).
type Pending struct {
	AsArbitrator int64 // the red dot on the 仲裁 entry
	AsParty      int64 // the red dot on 我的记录
}

// Total is UserMe.pending_arbitrations.
func (p Pending) Total() int64 { return p.AsArbitrator + p.AsParty }

// PendingCounts is UserMe.pending_as_arbitrator and pending_as_party for module account (CI-C-017 (5), CI-B-025
// (1)): the cases where userID has something to do now, the rows of listMyArbitrations with pending true, counted per
// role. As an arbitrator: an active member who has not voted while the case is deciding. As a party (the taker or the
// poster of kind bounty, the dissenter of kind review): a statement owed before the deadline or an answer to the
// current mediation round. A user who is a member of one case and a party of another counts in both; a case counts
// once, in the role the user has in it (a party is never a member of the same case). now is the caller's clock (the
// statement deadline). Read-only, no lock, on q: the pool, or the caller's transaction (AGENTS.md §8: never a second
// connection while a transaction is open).
func PendingCounts(ctx context.Context, q Querier, userID string, now time.Time) (Pending, error) {
	if !ids.ValidULID(userID) {
		return Pending{}, nil
	}
	posted, err := bounty.ArbitratedPostedBy(ctx, q, userID)
	if err != nil {
		return Pending{}, err
	}
	r, err := arbitrationdb.New(q).CountPendingCases(ctx, arbitrationdb.CountPendingCasesParams{UserID: userID, Posted: posted, Now: now})
	if err != nil {
		return Pending{}, fmt.Errorf("pending arbitrations: %w", err)
	}
	return Pending{AsArbitrator: r.AsArbitrator, AsParty: r.AsParty}, nil
}

// PendingCount is UserMe.pending_arbitrations, PendingCounts(...).Total(). Kept for module account's current
// interface until a2 switches to PendingCounts (CI-C-017 (5)); the owner removes it with that change.
func PendingCount(ctx context.Context, q Querier, userID string, now time.Time) (int64, error) {
	p, err := PendingCounts(ctx, q, userID, now)
	return p.Total(), err
}

// Users reads public user data owned by module B (account). It runs on the caller's transaction.
type Users interface {
	// Nicknames returns the public nickname of each id that names a user; absent ids are left out of the map.
	Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error)
}

// TicketRequest is the back-office ticket that B13 and R2 open with the arbitration (docs/state-machines.md §1 B13:
// "ticket kind arbitration_request"; §2.1 R2: target arbitration).
type TicketRequest struct {
	ArbitrationID string    // tickets.target_type = 'arbitration', target_id = this id
	CreatorID     string    // the applicant: the taker (kind bounty) or the dissenter (kind review)
	Now           time.Time // created_at; the SLA (ticket.sla_hours.arbitration_request) is the ticket module's
}

// Tickets opens the arbitration_request ticket. tickets and ticket_logs belong to module B, so B implements it
// (docs/contract-issues.md CI-A-022); this module calls it inside the transaction that creates the arbitration, so it
// must write on tx only and never take a second pool connection (AGENTS.md §8). An error rolls the request back.
type Tickets interface {
	OpenArbitrationRequest(ctx context.Context, tx pgx.Tx, r TicketRequest) error
}

// NoTickets is the Tickets used until module B builds its ticket writer (CI-A-022, owner decision 2026-12-26): it
// opens no ticket. Nothing in Phase 1 reads arbitration_request tickets yet (the admin console, FR-AD, is postponed).
type NoTickets struct{}

// OpenArbitrationRequest writes nothing.
func (NoTickets) OpenArbitrationRequest(context.Context, pgx.Tx, TicketRequest) error { return nil }

// ── Kind review (FR-RV-8, docs/state-machines.md §2.1 R2–R5): the claim side is module B's ──

// Errors a Reviews implementation returns (cmd/ maps module B's own errors to these, so this module never imports B).
var (
	// ErrPanelNotFound: the panel is unknown, still open, or (Panel) has no dissenter.
	ErrPanelNotFound = errors.New("review panel not found")
	// ErrClaimNotFound: the claim is unknown.
	ErrClaimNotFound = errors.New("claim not found")
	// ErrVerdictConflict: the claim is not in the state the transition needs (C7–C9 need provisional; C9 also needs
	// the panel to be the claim's newest closed panel with a dissenter). 409 ILLEGAL_STATE_TRANSITION, nothing written.
	ErrVerdictConflict = errors.New("claim verdict conflict")
)

// DissentFacts is what R2 checks about one closed panel, read with the panel and then its claim locked until the
// caller's transaction ends (module B's review.DissentFacts).
type DissentFacts struct {
	PanelID             string
	ClaimID             string
	DissenterID         *string    // review_panels.dissent_reviewer_id; nil: the panel closed without a dissenter (R1)
	Decision            *string    // the dissenter's own vote (supported | refuted): the verdict asked for
	DissentUntil        *time.Time // the end of the dissent window
	IsLatestClosedPanel bool       // the panel is the claim's newest closed panel
	Provisional         bool       // the claim's verdict_state is provisional
	ClaimCreatorID      string
	PanelReviewerIDs    []string // everyone who held a task on the panel (voted or recused), ascending
}

// PanelFacts is what a case of kind review needs about its panel after R2, read without a lock: the dissenter's vote
// (ArbitrationView.dissent_decision; the verdict R5 sets, the opposite of the one R4 keeps) and who R3 excludes.
type PanelFacts struct {
	ClaimID          string
	Decision         string   // the dissenter's vote (supported | refuted)
	Verdict          string   // the claim's current verdict ("" when it has none): review.arbitration_closed after R4
	ClaimCreatorID   string   // excluded from the draw (R3)
	PanelReviewerIDs []string // excluded from the draw (R3), the dissenter included; ascending
}

// Reviews is the claim side of review-dissent arbitration (module B's review.ArbitrationSide, adapted in
// cmd/internal/adapters; CI-A-022 (2), names agreed with a2). Every method runs on the caller's transaction and never
// takes a second pool connection (AGENTS.md §8). Lock order: this module's case row (when one is held), then the panel
// row, then the claim row (the order voteReview and module B's scans use).
type Reviews interface {
	// LatestClosedPanel returns the id of claimID's newest closed panel, "" when it has none. No lock: DissentFacts
	// checks it again under its locks. ErrClaimNotFound when the claim does not exist.
	LatestClosedPanel(ctx context.Context, tx pgx.Tx, claimID string) (string, error)
	// DissentFacts locks the panel (FOR UPDATE) and then its claim (FOR NO KEY UPDATE) and returns what R2 checks.
	DissentFacts(ctx context.Context, tx pgx.Tx, panelID string) (DissentFacts, error)
	// Panel reads PanelFacts without a lock (a read-only transaction may call it).
	Panel(ctx context.Context, tx pgx.Tx, panelID string) (PanelFacts, error)
	// PauseObservation is C7 (R2): the provisional claim's due_at becomes NULL. Call DissentFacts first in tx.
	PauseObservation(ctx context.Context, tx pgx.Tx, claimID string) error
	// ResumeObservation is C8 (R4, dismissed): the verdict stays and the 48 h observation restarts at now. acceptedAt
	// is when the case was accepted (R2, arbitrations.created_at): active evidence created after the deciding panel
	// closed and before it sends the claim to C5 instead (CI-B-020 (6)).
	ResumeObservation(ctx context.Context, tx pgx.Tx, claimID string, acceptedAt, now time.Time) error
	// FlipVerdict is C9 (R5, upheld): verdict := the panel's dissent_decision (module B reads it), the observation
	// restarts at now; acceptedAt as in ResumeObservation.
	FlipVerdict(ctx context.Context, tx pgx.Tx, panelID string, acceptedAt, now time.Time) error
	// Forget drops the cached claim page; call it after the transaction that changed the claim committed.
	Forget(ctx context.Context, claimID string)
}

// Querier is a pool or a transaction (pgxpool.Pool and pgx.Tx both satisfy it).
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PanelArbitrations returns, for each id of panelIDs that has a review-dissent arbitration (open or closed), the id of
// that arbitration; other ids are absent (module B: ReviewTask.arbitration_id, CI-B-017 (5)). Read-only and lock-free,
// on q: the pool for a read outside a transaction (listAssignedReviews), or the caller's transaction (AGENTS.md §8).
func PanelArbitrations(ctx context.Context, q Querier, panelIDs []string) (map[string]string, error) {
	out := map[string]string{}
	valid := make([]string, 0, len(panelIDs))
	for _, id := range panelIDs {
		if ids.ValidULID(id) {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return out, nil
	}
	rows, err := arbitrationdb.New(q).PanelArbitrations(ctx, valid)
	if err != nil {
		return nil, fmt.Errorf("panel arbitrations: %w", err)
	}
	for _, r := range rows {
		out[r.PanelID] = r.ID
	}
	return out, nil
}

// PanelHasArbitration is R2's "no arbitration for this panel yet" (module B: ReviewTask.can_request_arbitration): true
// when panelID already has a review-dissent arbitration, open or closed. Read-only, on q (pool or transaction).
func PanelHasArbitration(ctx context.Context, q Querier, panelID string) (bool, error) {
	m, err := PanelArbitrations(ctx, q, []string{panelID})
	if err != nil {
		return false, err
	}
	_, ok := m[panelID]
	return ok, nil
}

package bounty

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this
// module needs from others: Directory is filled by cmd/api so that bounty never reads the claim or user tables
// through another module's package (AGENTS.md §3).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// RecentBountyWindow is how long an ended bounty still counts as "recent" for ClaimBountyIDs
// (docs/contract-issues.md CI-B-004 (2), owner decision 2026-12-22: 30 days).
const RecentBountyWindow = 30 * 24 * time.Hour

// MaxClaimBountyIDs caps ClaimBountyIDs (docs/contract-issues.md CI-A-006, owner decision 2026-12-22: 50).
const MaxClaimBountyIDs = 50

// ClaimBountyIDs lists the bounty ids of claimID for ClaimDetail.bounty_ids ("open or recent bounties",
// CI-B-004 (2), CI-A-006): every bounty that has not ended (open, in_progress, ai_precheck, pending_acceptance,
// rejected, arbitrating), plus every bounty that reached a terminal status (completed, refunded, cancelled) at or
// after now − RecentBountyWindow. An open bounty whose deadline has passed is still listed until the B3 scan refunds
// it (CI-045). Newest first (created_at, then id, descending), at most MaxClaimBountyIDs: on a claim with more, the
// oldest are left out, whatever their status. claimID must be the canonical uppercase ULID as stored
// (ids.ValidULID); an unknown or malformed id gives an empty, non-nil slice.
//
// Read-only, on the caller's transaction tx: it never takes a second pool connection (AGENTS.md §8) and sees the same
// snapshot as the rest of the caller's reads. now comes from the caller's clock.
func ClaimBountyIDs(ctx context.Context, tx pgx.Tx, claimID string, now time.Time) ([]string, error) {
	out := []string{}
	if !ids.ValidULID(claimID) {
		return out, nil
	}
	rows, err := bountydb.New(tx).ListClaimBountyIDs(ctx, bountydb.ListClaimBountyIDsParams{
		ClaimID: claimID, EndedSince: now.Add(-RecentBountyWindow), MaxIds: MaxClaimBountyIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("claim bounty ids: %w", err)
	}
	return append(out, rows...), nil
}

var (
	// ErrBountyNotFound: TakerOf was given an id that names no bounty (a malformed id included).
	ErrBountyNotFound = errors.New("bounty not found")
	// ErrNoTaker: the bounty exists but has no taker (open, cancelled, refunded before a take, or reopened by B8).
	ErrNoTaker = errors.New("bounty has no taker")
)

// TakerRef is the taker of a bounty and the claim the bounty is about.
type TakerRef struct {
	TakerID string // users.id of the current taker
	ClaimID string // claims.id; the domain is read from module claim (CI-B-016 (2))
}

// TakerOf returns the current taker and the claim of bountyID, for the reputation consumer of module B on
// bounty.status_changed (docs/state-machines.md §8 bounty_accepted; CI-B-016 (2), option (a)). Errors: ErrBountyNotFound
// when no bounty has that id, ErrNoTaker when it has no taker; test them with errors.Is. A completed bounty keeps its
// taker for good, so the answer for one is final.
//
// Read-only and without a lock, on the caller's transaction tx: it never takes a second pool connection (AGENTS.md §8).
func TakerOf(ctx context.Context, tx pgx.Tx, bountyID string) (TakerRef, error) {
	if !ids.ValidULID(bountyID) {
		return TakerRef{}, ErrBountyNotFound
	}
	r, err := bountydb.New(tx).GetBountyTaker(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return TakerRef{}, ErrBountyNotFound
	}
	if err != nil {
		return TakerRef{}, fmt.Errorf("bounty taker: %w", err)
	}
	if r.TakerID == nil {
		return TakerRef{}, ErrNoTaker
	}
	return TakerRef{TakerID: *r.TakerID, ClaimID: r.ClaimID}, nil
}

// RecordPrecheckTask remembers, on the caller's transaction, that taskID is the ai.precheck_requested task of
// submissionID, so that an ai.task_failed (which carries only the task_id) finds its submission (B9b, E54). The
// ai-task-dispatcher calls it in the transaction that writes the task (docs/contract-issues.md CI-A-013 (1)). It
// writes nothing when the submission already has a task or an outcome; recorded reports whether it wrote.
func RecordPrecheckTask(ctx context.Context, tx pgx.Tx, submissionID, taskID string, now time.Time) (recorded bool, err error) {
	if !ids.ValidULID(submissionID) || !ids.ValidULID(taskID) {
		return false, errors.New("record precheck task: malformed id")
	}
	n, err := bountydb.New(tx).RecordPrecheckTask(ctx, bountydb.RecordPrecheckTaskParams{ID: submissionID, TaskID: taskID, Now: now})
	if err != nil {
		return false, fmt.Errorf("record precheck task: %w", err)
	}
	return n == 1, nil
}

// RecordVerifyTask records, on the caller's transaction, that taskID is the verify task dispatched now for the AI
// bounty bountyID (bounties.ai_verify_task_id, migration 0017; CI-A-028 (1)). The ai-task-dispatcher calls it in the
// transaction that writes ai.verify_requested, on every attempt: the new task replaces the previous one, whose result
// or failure is then ignored (ApplyVerifyResult, FailVerifyTask). It writes nothing when the bounty is not a mode=ai
// bounty in open or in_progress (unknown, refunded, taken over by the pre-check…); recorded reports whether it wrote,
// and a dispatcher that gets false should not send the task. A taskID already recorded on another bounty is an error
// (uq_bounties_ai_verify_task).
func RecordVerifyTask(ctx context.Context, tx pgx.Tx, bountyID, taskID string) (recorded bool, err error) {
	if !ids.ValidULID(bountyID) || !ids.ValidULID(taskID) {
		return false, errors.New("record verify task: malformed id")
	}
	n, err := bountydb.New(tx).RecordVerifyTask(ctx, bountydb.RecordVerifyTaskParams{ID: bountyID, TaskID: &taskID})
	if err != nil {
		return false, fmt.Errorf("record verify task: %w", err)
	}
	return n == 1, nil
}

// Material is one verified submission material: an object the taker uploaded through presignUpload.
type Material struct {
	Key  string // the key the taker sent in material_keys
	Mime string // the type the object store checked
	Size int64  // bytes
}

var (
	// ErrMaterialInvalid: a material key names no usable object of the caller (missing, foreign, too large, wrong
	// type). Submit answers 400 on evidence[i].material_keys.
	ErrMaterialInvalid = errors.New("material invalid")
	// ErrMaterialsUnavailable: the object store is not configured or cannot answer now. Submit answers 400 on
	// evidence[i].material_keys, so the taker can submit with a source link instead (architecture 11.3, degrade).
	ErrMaterialsUnavailable = errors.New("materials unavailable")
)

// Materials is what this module needs from the object store of evidence materials, which module claim owns
// (FR-CL-5). cmd/api adapts claim's implementation to it (CI-A-004 (4), CI-C-005 (1)); bounty never imports claim.
// Implementations never use PostgreSQL, so calling them inside a transaction takes no second pool connection
// (AGENTS.md §8).
type Materials interface {
	// Verify returns one Material per key, in order, when every key names an object that userID uploaded, of an
	// accepted type and size. Errors wrap ErrMaterialInvalid or ErrMaterialsUnavailable. It asks the object store
	// over the network; Submit calls it before it locks the bounty row.
	Verify(ctx context.Context, userID string, keys []string) ([]Material, error)
	// DownloadURL returns a link that reads the object of key for 15 minutes (MaterialRef.download_url). Local
	// signing only, no network I/O: getBounty calls it inside its read transaction for every material it shows.
	DownloadURL(ctx context.Context, key string) (string, error)
}

// NoMaterials is the Materials of a module built without an object store: every material is refused as
// unavailable, and no stored material can be linked.
type NoMaterials struct{}

// Verify always fails with ErrMaterialsUnavailable.
func (NoMaterials) Verify(context.Context, string, []string) ([]Material, error) {
	return nil, ErrMaterialsUnavailable
}

// DownloadURL always fails with ErrMaterialsUnavailable.
func (NoMaterials) DownloadURL(context.Context, string) (string, error) {
	return "", ErrMaterialsUnavailable
}

// ClaimInfo is what a bounty needs to know about its claim.
type ClaimInfo struct {
	ID     string
	Title  string
	Domain string // yt_domain code
	Folded bool   // claims.status = 'folded' (E34: no new bounty)
}

// ErrClaimNotFound is returned by Directory.Claim when the claim does not exist.
var ErrClaimNotFound = errors.New("claim not found")

// TakerInfo is what B2 (take) needs to know about the would-be taker.
type TakerInfo struct {
	Kind       string // users.kind: "human" or "ai"
	Reputation int64  // user_domain_reputation.score in the requested domain; 0 when the user has no row there
}

// Directory reads data owned by module B (claims, users, reputation). Until B exposes it in claim/api.go and
// account/api.go, cmd/api provides a read-only adapter (docs/contract-issues.md CI-040).
//
// All methods run on the caller's transaction tx, never on a second pool connection: a request that already holds
// a transaction connection and waits for another one can exhaust the pool. Claim must lock the claim row against
// concurrent changes (FOR SHARE), so a claim cannot be folded between the check and the commit (E34).
type Directory interface {
	Claim(ctx context.Context, tx pgx.Tx, id string) (ClaimInfo, error) // ErrClaimNotFound when absent
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
	// Taker returns the kind of userID and its reputation in domain (a yt_domain code). The user exists: the caller
	// is authenticated.
	Taker(ctx context.Context, tx pgx.Tx, userID, domain string) (TakerInfo, error)

	// The bounty hall (listBounties) reads the following without locks; they may run in a read-only transaction.

	// ClaimRefs returns ID, Title and Domain of each id that names a claim (Folded is not filled). Absent ids are
	// left out of the map.
	ClaimRefs(ctx context.Context, tx pgx.Tx, ids []string) (map[string]ClaimInfo, error)
	// Nicknames returns the public nickname of each id that names a user. Absent ids are left out of the map.
	Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error)
	// DomainClaimIDs returns the id of every claim in domain (a yt_domain code), for the hall's domain filter. The
	// list is unbounded (docs/contract-issues.md CI-A-011).
	DomainClaimIDs(ctx context.Context, tx pgx.Tx, domain string) ([]string, error)
	// FavouriteID returns the id of userID's favourite of bountyID (BountyDetail.my_favourite_id, CI-A-029 (1)), nil
	// when the user has not saved it. Read-only, no lock (module claim owns favourites; cmd/api adapts
	// claim.FavouriteID).
	FavouriteID(ctx context.Context, tx pgx.Tx, userID, bountyID string) (*string, error)
}

// UserSum is what a user's bounties say the ledger must hold for that user (docs/state-machines.md §7). The
// reconcile job in cmd/worker hands it to ledger.Reconcile (CI-A-008 (2)).
type UserSum struct {
	Fees          int64 // Σ fee of the bounties the user published: consumption (P-PUBLISH, credited to platform_income)
	Frozen        int64 // Σ reward + compensation_hold of the user's bounties that have not ended
	RewardsPaid   int64 // Σ reward of the user's completed bounties: settled to the taker (P-SETTLE)
	RewardsEarned int64 // Σ reward of the completed bounties the user took (P-SETTLE)
}

// UserSums returns the UserSum of every user in userIDs that has a bounty (as poster or taker). A bounty completed by
// mediation (B16) counts 0 in RewardsPaid and RewardsEarned: MediatedBounties lists it for the caller, who adds the
// taker's part. A bounty completed for the taker by arbitration (B14) counts its reward here (P-SETTLE);
// CompensatedBounties lists it for the caller, who adds P-COMPENSATE. userIDs nil = every user. Read-only, on the
// caller's transaction (the same snapshot as the ledger's reads; it never takes a second pool connection, AGENTS.md
// §8).
func UserSums(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]UserSum, error) {
	rows, err := bountydb.New(tx).ReconcileUserSums(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("bounty user sums: %w", err)
	}
	sums := make(map[string]UserSum, len(rows))
	for _, r := range rows {
		sums[r.UserID] = UserSum{Fees: r.Fees, Frozen: r.Frozen, RewardsPaid: r.RewardsPaid, RewardsEarned: r.RewardsEarned}
	}
	return sums, nil
}

// CompensatedBounty is a completed bounty that went through arbitration and was not mediated (B14), as the
// reconciliation needs it: P-COMPENSATE paid Hold out of the poster's frozen account, split as module arbitration
// recorded it. Consumed is false when the hold was not consumed (no B14 can leave it so: the caller reports it).
type CompensatedBounty struct {
	ID, PosterID, TakerID string // TakerID "" when the bounty has none (a hand-made row: the caller reports it)
	Hold                  int64  // compensation_hold frozen at publish
	Consumed              bool   // hold_state = consumed
}

// CompensatedBounties returns the bounties completed through arbitration and not mediated of the users in userIDs (as
// poster or taker; nil = every user), ascending id; a completed bounty whose hold is consumed is listed even without an
// arbitrating event. Read-only, on the caller's transaction (AGENTS.md §8).
func CompensatedBounties(ctx context.Context, tx pgx.Tx, userIDs []string) ([]CompensatedBounty, error) {
	rows, err := bountydb.New(tx).ReconcileCompensatedBounties(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("compensated bounties: %w", err)
	}
	out := make([]CompensatedBounty, 0, len(rows))
	for _, r := range rows {
		out = append(out, CompensatedBounty{
			ID: r.ID, PosterID: r.PosterID, TakerID: r.TakerID, Hold: r.CompensationHold, Consumed: r.HoldState == HoldConsumed,
		})
	}
	return out, nil
}

// MediatedBounty is a bounty completed by mediation (B16), as the reconciliation needs it: P-MEDIATE paid the taker
// floor(Reward × ratio / 100) out of the poster's frozen reward, the ratio being module arbitration's.
type MediatedBounty struct {
	ID, PosterID, TakerID string
	Reward                int64
}

// MediatedBounties returns the bounties completed by mediation (B16) of the users in userIDs (as poster or taker; nil
// = every user), ascending id. Read-only, on the caller's transaction (AGENTS.md §8).
func MediatedBounties(ctx context.Context, tx pgx.Tx, userIDs []string) ([]MediatedBounty, error) {
	rows, err := bountydb.New(tx).ReconcileMediatedBounties(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("mediated bounties: %w", err)
	}
	out := make([]MediatedBounty, 0, len(rows))
	for _, r := range rows {
		out = append(out, MediatedBounty{ID: r.ID, PosterID: r.PosterID, TakerID: r.TakerID, Reward: r.Reward})
	}
	return out, nil
}

// ArbitrationParties is what module arbitration needs to know about a bounty under arbitration: who is who and the
// compensation hold frozen at publish (B1), which A1 copies into arbitrations.compensation_hold.
type ArbitrationParties struct {
	BountyID         string
	ClaimID          string // the arbitrators' reputation is counted in this claim's domain (A2)
	PosterID         string
	TakerID          string
	CompensationHold int64
}

// ArbitrationSide is the part of the bounty state machine that module arbitration drives: B13 (request, FR-AR-1) and
// B14 and B15 (outcome taker, FR-AR-5; poster, FR-AR-2) today, B16 with FR-AR-3. cmd/api builds it with NewArbitrationSide and adapts it
// to arbitration's own interface, so module arbitration never imports this package (the CI-040 pattern).
type ArbitrationSide struct{ svc *Service }

// NewArbitrationSide builds the ArbitrationSide from the same dependencies as the mounted module (Pool, Clock).
func NewArbitrationSide(d Deps) ArbitrationSide { return ArbitrationSide{svc: NewService(d)} }

// RequestArbitration is B13 (docs/state-machines.md §1) on the caller's transaction tx: lock the bounty row (unknown
// or malformed id → 404 NOT_FOUND) → the caller is not its taker, or the bounty is not mode=human (an AI taker cannot
// request arbitration, CI-024) → 403 FORBIDDEN → a rejected bounty whose due_at has passed → 409
// ILLEGAL_STATE_TRANSITION (the no-reply scan refunds it) → Apply(TrigRequestArbitration): only from rejected, else
// 409 ILLEGAL_STATE_TRANSITION; to arbitrating with its bounty_events row and its bounty.status_changed outbox row, reason
// arbitration_requested. No points move: the reward and the hold stay frozen (B13 ledger "—"), and the poster's balance
// is never read (CI-022). The row stays locked until tx ends, so the caller creates the arbitration (A1) in the same
// transaction and a concurrent request waits for it. It takes no second pool connection (AGENTS.md §8).
func (a ArbitrationSide) RequestArbitration(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (ArbitrationParties, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return ArbitrationParties{}, err
	}
	if b.TakerID == nil || *b.TakerID != callerID || b.Mode != ModeHuman {
		return ArbitrationParties{}, yterr.ErrForbidden
	}
	// The taker's 48 h to answer a rejection end at due_at; from then on the no-reply scan (B12) owns the bounty, as
	// Reject leaves a due pending_acceptance bounty to the auto-accept scan (CI-A-005). Without this a late request
	// would race the scan into a different end state (arbitrating vs refunded). Contract text: CI-A-022 (3).
	if Status(b.Status) == StatusRejected && b.DueAt != nil && !now.Before(*b.DueAt) {
		return ArbitrationParties{}, refuse(Status(b.Status), TrigRequestArbitration, errResponseWindowClosed)
	}
	// E6: already arbitrating. The arbitration module answers ARBITRATION_ALREADY_REQUESTED, not
	// ILLEGAL_STATE_TRANSITION, so this refusal is not counted in state_transition_failures_total (CI-O-010).
	if Status(b.Status) == StatusArbitrating {
		return ArbitrationParties{}, yterr.ErrIllegalState
	}
	nb, err := a.svc.Apply(ctx, tx, b, TrigRequestArbitration, &callerID, now)
	if err != nil {
		return ArbitrationParties{}, err
	}
	return ArbitrationParties{BountyID: nb.ID, ClaimID: nb.ClaimID, PosterID: nb.PosterID, TakerID: callerID, CompensationHold: nb.CompensationHold}, nil
}

// Arbitration outcomes that CloseArbitration turns into a bounty transition (arbitrations.outcome, kind bounty).
const (
	ArbitrationOutcomeTaker    = "taker"    // B14, FR-AR-5
	ArbitrationOutcomePoster   = "poster"   // B15
	ArbitrationOutcomeMediated = "mediated" // B16, FR-AR-3
)

// ErrUnknownOutcome: CloseArbitration was asked for an outcome that is not one of kind bounty's (taker, poster,
// mediated). Nothing is written.
var ErrUnknownOutcome = errors.New("unknown arbitration outcome")

// ArbitrationClose is the outcome of a closed kind=bounty case, as CloseArbitration applies it.
type ArbitrationClose struct {
	Outcome      string        // ArbitrationOutcomeTaker | ArbitrationOutcomePoster | ArbitrationOutcomeMediated
	Compensation *Compensation // outcome taker only: who shares the hold and the percentages in force; nil otherwise
	Mediation    *Mediation    // outcome mediated only: the ratio of the accepted round; nil otherwise
}

// CloseArbitration is the bounty side of a closed arbitration, on the caller's transaction tx (the one that closes the
// case): lock the bounty row (404 when unknown), then
//
//   - outcome poster → B15: arbitrating → refunded, P-REFUND of the reward and P-RELEASE of the whole hold back to the
//     poster, no compensation; it returns the zero ArbitrationPaid;
//   - outcome taker → B14: arbitrating → completed, P-SETTLE of the reward to the taker and P-COMPENSATE of the whole
//     hold (taker, the three arbitrators of c.Compensation, the platform; conventions §3), hold_state consumed; it
//     returns the split it paid (ArbitrationPaid: the hold and its parts, which module arbitration records in
//     arbitrations.compensation, compensation_taker and arbitration_members.compensation, CI-A-024). A missing or
//     wrong c.Compensation is an error and nothing is written;
//   - outcome mediated → B16: arbitrating → completed, P-MEDIATE of the reward by c.Mediation.Ratio (conventions §3:
//     floor to the taker, the rest back to the poster) and P-RELEASE of the whole hold, hold_state released, reason
//     mediated; it returns the zero ArbitrationPaid. A missing ratio or one that is not 70, 60 or 50 is an error and nothing is written;
//
// B14 and B16 set result_public_at = now + bounty.result_public_days (read on tx), as B10 does (CI-A-031 (2)).
// B14 and B15 with reason arbitrated; all with actor system, a bounty_events row and bounty.status_changed. From any
// other state → 409 ILLEGAL_STATE_TRANSITION, nothing written; an unknown outcome → ErrUnknownOutcome. The postings use
// the deterministic keys of docs/state-machines.md §0 rule 4, so a replay posts nothing twice. It takes no second pool
// connection (AGENTS.md §8).
func (a ArbitrationSide) CloseArbitration(ctx context.Context, tx pgx.Tx, bountyID string, c ArbitrationClose, now time.Time) (ArbitrationPaid, error) {
	var trig Trigger
	var eff Effects
	switch c.Outcome {
	case ArbitrationOutcomePoster:
		trig = TrigArbitratedPoster
	case ArbitrationOutcomeTaker:
		trig = TrigArbitratedTaker
		if c.Compensation == nil {
			return ArbitrationPaid{}, fmt.Errorf("bounty %s: outcome taker without compensation input", bountyID)
		}
		eff.Compensation = c.Compensation
	case ArbitrationOutcomeMediated:
		trig = TrigMediated
		if c.Mediation == nil || !ValidMediationRatio(c.Mediation.Ratio) {
			return ArbitrationPaid{}, fmt.Errorf("bounty %s: outcome mediated without a ratio of 70, 60 or 50", bountyID)
		}
		eff.Mediation = c.Mediation
	default:
		return ArbitrationPaid{}, fmt.Errorf("bounty %s: outcome %q: %w", bountyID, c.Outcome, ErrUnknownOutcome)
	}
	if trig != TrigArbitratedPoster {
		// B14 and B16 reach completed and set result_public_at (CI-A-031 (2)). The parameter is read on tx, never
		// through the pool, because the caller's transaction is open (AGENTS.md §8). A fresh reader: no cache to age.
		d, err := params.New(tx, clock.Real{}).Int(ctx, ParamResultPublicDays)
		if err != nil {
			return ArbitrationPaid{}, fmt.Errorf("bounty %s: %w", bountyID, err)
		}
		if d <= 0 {
			return ArbitrationPaid{}, fmt.Errorf("bounty %s: %s must be positive, is %d", bountyID, ParamResultPublicDays, d)
		}
		eff.Timing.ResultPublicAfter = time.Duration(d) * 24 * time.Hour
	}
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return ArbitrationPaid{}, err
	}
	nb, err := a.svc.ApplyWith(ctx, tx, b, trig, nil, now, eff)
	if err != nil {
		return ArbitrationPaid{}, err
	}
	if nb.HoldState != HoldConsumed {
		return ArbitrationPaid{}, nil
	}
	// The same pure function, on the same row and percentages, that built P-COMPENSATE inside ApplyWith
	// (compensatePosting), so the parts reported are the parts posted.
	split, err := ledger.CompensationShares(nb.Reward, nb.CompensationHold, c.Compensation.PctTaker, c.Compensation.PctArbitrators)
	if err != nil {
		return ArbitrationPaid{}, fmt.Errorf("bounty %s: compensation split: %w", bountyID, err)
	}
	return ArbitrationPaid{Hold: nb.CompensationHold, Taker: split.Taker, Each: split.Each, Platform: split.Platform}, nil
}

// ArbitrationPaid is what P-COMPENSATE paid out of the poster's frozen hold when a case closed for the taker (B14):
// Taker to the taker, Each to each of the three arbitrators, Platform to platform_income; Taker + 3×Each + Platform =
// Hold exactly (docs/conventions.md §3). The zero value for every other outcome.
type ArbitrationPaid struct {
	Hold, Taker, Each, Platform int64
}

// ArbitrationPartiesOf returns the poster, the taker and the hold of bountyID, for getArbitration (my_role). Errors:
// ErrBountyNotFound when no bounty has that id, ErrNoTaker when it has no taker; test them with errors.Is. Read-only
// and without a lock, on the caller's transaction tx (AGENTS.md §8).
func ArbitrationPartiesOf(ctx context.Context, tx pgx.Tx, bountyID string) (ArbitrationParties, error) {
	if !ids.ValidULID(bountyID) {
		return ArbitrationParties{}, ErrBountyNotFound
	}
	b, err := bountydb.New(tx).GetBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArbitrationParties{}, ErrBountyNotFound
	}
	if err != nil {
		return ArbitrationParties{}, fmt.Errorf("bounty parties: %w", err)
	}
	if b.TakerID == nil {
		return ArbitrationParties{}, ErrNoTaker
	}
	return ArbitrationParties{BountyID: b.ID, ClaimID: b.ClaimID, PosterID: b.PosterID, TakerID: *b.TakerID, CompensationHold: b.CompensationHold}, nil
}

// Arbitrations is what getBounty needs from module arbitration: the id of the bounty's arbitration
// (BountyDetail.arbitration_id). cmd/api fills Deps.Arbitrations; nil means arbitration_id stays null.
type Arbitrations interface {
	// ForBounty returns the arbitration id of bountyID, "" when it has none. Read-only, on the caller's transaction
	// tx: it must not take a second pool connection (AGENTS.md §8).
	ForBounty(ctx context.Context, tx pgx.Tx, bountyID string) (string, error)
}

// Querier is a pool or a transaction (pgxpool.Pool and pgx.Tx both satisfy it), so other modules can name the type of
// q in the read functions below without importing bountydb.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ArbitratedPostedBy returns the ids of the bounties posterID published that went to arbitration (B13), in ascending
// order; an empty, non-nil slice when there are none or posterID is malformed. For module arbitration, which has no
// poster column (the poster is the respondent of a kind=bounty case): listMyArbitrations role=party and
// UserMe.pending_arbitrations. Read-only, no lock, on q: the caller's transaction or the pool (AGENTS.md §8).
// Direction rule: module arbitration imports these functions, so module bounty must never import module arbitration
// (it reaches arbitration only through its Arbitrations interface, filled in cmd/api).
func ArbitratedPostedBy(ctx context.Context, q Querier, posterID string) ([]string, error) {
	out := []string{}
	if !ids.ValidULID(posterID) {
		return out, nil
	}
	rows, err := bountydb.New(q).ArbitratedPostedBy(ctx, posterID)
	if err != nil {
		return nil, fmt.Errorf("arbitrated bounties of poster: %w", err)
	}
	return append(out, rows...), nil
}

// Parties is who a bounty is about, in any state: the poster, the taker ("" when it has none now) and the claim.
type Parties struct {
	BountyID string
	PosterID string
	TakerID  string
	ClaimID  string
}

// PartiesOf returns the Parties of bountyID, for the notifications of module claim (CI-B-028 (3)): the poster of a
// bounty without a taker (B3 no_taker, B8 reopened, B3b from open), and the current taker if any. The taker at the
// time of an event is in bounty.status_changed's taker_id: use that one for a late or replayed event. Errors:
// ErrBountyNotFound when no bounty has that id (a malformed id included); test it with errors.Is. Read-only, no lock,
// on q (the caller's transaction or the pool, AGENTS.md §8).
func PartiesOf(ctx context.Context, q Querier, bountyID string) (Parties, error) {
	if !ids.ValidULID(bountyID) {
		return Parties{}, ErrBountyNotFound
	}
	b, err := bountydb.New(q).GetBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Parties{}, ErrBountyNotFound
	}
	if err != nil {
		return Parties{}, fmt.Errorf("bounty parties: %w", err)
	}
	p := Parties{BountyID: b.ID, PosterID: b.PosterID, ClaimID: b.ClaimID}
	if b.TakerID != nil {
		p.TakerID = *b.TakerID
	}
	return p, nil
}

// ClaimIDsOf returns the claim id of each id of bountyIDs that names a bounty; other ids are absent. For module
// arbitration (the title of a kind=bounty case) and for module claim's adapter in cmd/ (the titles of saved bounties,
// CI-B-027). Read-only, no lock, on q (the caller's transaction or the pool).
func ClaimIDsOf(ctx context.Context, q Querier, bountyIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(bountyIDs))
	valid := make([]string, 0, len(bountyIDs))
	for _, id := range bountyIDs {
		if ids.ValidULID(id) {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return out, nil
	}
	rows, err := bountydb.New(q).BountyClaimIDs(ctx, valid)
	if err != nil {
		return nil, fmt.Errorf("claims of bounties: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = r.ClaimID
	}
	return out, nil
}

// RatingWindow reads bounty.rating_window_days (FR-BT-8), for ServiceRatingOf. It may query the pool (params cache
// miss): call it before any transaction is open (AGENTS.md §8).
func RatingWindow(ctx context.Context, p *params.Reader) (time.Duration, error) {
	d, err := p.Int(ctx, ParamRatingWindowDays)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be positive: %d", ParamRatingWindowDays, d)
	}
	return time.Duration(d) * 24 * time.Hour, nil
}

// ReferencedMaterialKeys returns which of keys a bounty submission refers to (an entry of some evidence item's
// material_keys in bounty_submissions.evidence_refs), as a set, for the clean-up job of unused uploads (CI-O-012 (3);
// module claim's worker job wires it in cmd/). Exact, case-sensitive key match. One statement for the whole list (one
// scan of bounty_submissions, see the query), so the caller passes its batch, not one key at a time; an empty list
// sends nothing. Read-only, no lock, on q (the pool; never inside a transaction that waits on the object store). An
// error means "unknown": the caller must then delete nothing. The answer is a snapshot of committed submissions: a
// submission whose materials were verified but which has not committed yet is not in it, so the caller deletes only
// objects older than its age limit (an upload is submitted within minutes of verification, never after a day).
func ReferencedMaterialKeys(ctx context.Context, q Querier, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(keys) == 0 {
		return out, nil
	}
	found, err := bountydb.New(q).ReferencedMaterialKeys(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("referenced material keys: %w", err)
	}
	for _, k := range found {
		out[k] = true
	}
	return out, nil
}

// ServiceRatingOf returns userID's service score for PublicProfile.service_rating (FR-BT-8, CI-O-008), for module
// account's adapter in cmd/: the count and the mean (one decimal, half up) of the ratings userID received as poster or
// taker that userID may already see, that is, the bounty's window is closed (completion + window ≤ now) or userID
// has rated the other party on that bounty. A hidden rating is not counted, so the average does not move until it may
// be seen. Average is nil when count is 0; an unknown or malformed id gives count 0. Read-only, no lock, on q (the
// pool or the caller's transaction); window comes from RatingWindow, read before any transaction opens.
func ServiceRatingOf(ctx context.Context, q Querier, userID string, window time.Duration, now time.Time) (oapi.ServiceRatingSummary, error) {
	if !ids.ValidULID(userID) {
		return oapi.ServiceRatingSummary{}, nil
	}
	r, err := bountydb.New(q).ServiceRatingTotals(ctx, bountydb.ServiceRatingTotalsParams{UserID: userID, ClosedBefore: now.Add(-window)})
	if err != nil {
		return oapi.ServiceRatingSummary{}, fmt.Errorf("service rating: %w", err)
	}
	out := oapi.ServiceRatingSummary{Count: int(r.N)}
	if r.N > 0 {
		avg := float32(meanTenths(r.Stars, r.N)) / 10
		out.Average = &avg
	}
	return out, nil
}

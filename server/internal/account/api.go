package account

// api.go is the only part of this package other modules may use (make lint-deps). Other modules never read the users
// table themselves (AGENTS.md §3); they get what they need here.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ErrUserNotFound is returned when the user id names no user.
var ErrUserNotFound = errors.New("user not found")

// PendingArbitrations gives UserMe.pending_as_arbitrator, pending_as_party and their sum pending_arbitrations (FR-AC-7,
// CI-B-025 (1), CI-C-017 (5)): the cases where userID is an active arbitrator who has not voted in deciding (the red
// dot on the 仲裁 entry), or a party who still owes a statement or an answer to the open mediation round (the red dot
// on 我的记录). Module arbitration owns the data; cmd/api adapts its read-only function. It runs on the pool with no
// transaction open. nil in Deps: the three fields are absent, which the contract reads as 0. An error is logged and
// the three fields are left out: a missing red dot must not fail login or getMe.
type PendingArbitrations interface {
	PendingArbitrations(ctx context.Context, userID string) (Pending, error)
}

// Pending is the caller's pending arbitration cases per role (CI-C-017 (5)).
type Pending struct {
	AsArbitrator int // UserMe.pending_as_arbitrator
	AsParty      int // UserMe.pending_as_party
}

// UnreadNotifications gives UserMe.unread_notifications, the red dot of the notification centre (FR-AC-5, CI-C-016
// (5)). Module notification owns the data; cmd/api adapts its read-only function. It runs on the pool with no
// transaction open. nil in Deps: the field is absent (read as 0). An error is logged and the field left out, as for
// PendingArbitrations.
type UnreadNotifications interface {
	UnreadNotifications(ctx context.Context, userID string) (int64, error)
}

// ServiceRatings gives PublicProfile.service_rating, the user's service score (服务评分, FR-BT-8, CI-O-008). Module
// bounty owns the ratings; cmd/api adapts its read-only ServiceRatingOf. It runs on the pool with no transaction
// open. nil in Deps: the field is absent. An error is logged and the field left out: the rest of a public profile is
// still worth showing.
type ServiceRatings interface {
	ServiceRating(ctx context.Context, userID string) (oapi.ServiceRatingSummary, error)
}

// Directory reads public user data on the caller's transaction, so a request that already holds a transaction never
// takes a second pool connection (AGENTS.md §8).
type Directory struct{}

// Nickname returns the public nickname of userID.
func (Directory) Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	u, err := accountdb.New(tx).GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("user %s: %w", userID, err)
	}
	return u.Nickname, nil
}

// Nicknames returns the public nicknames of userIDs in one read (a page of comment authors). An id that names no user
// is absent from the map.
func (Directory) Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(userIDs))
	if len(userIDs) == 0 {
		return out, nil
	}
	rows, err := accountdb.New(tx).GetNicknames(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("nicknames: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = r.Nickname
	}
	return out, nil
}

// ── Reputation (FR-RV-6, FR-RV-7, docs/state-machines.md §8) ──
//
// Reputation is per (user, domain), never below 0, and changes only by the fixed steps in config_params
// reputation.delta.<reason>. Every change is one row of the append-only reputation_events, and
// user_domain_reputation.score is exactly the sum of the user's events in that domain: an event records the change
// that was applied, so a step that would go below 0 is recorded as the part that was applied (a -3 at score 1 is
// stored as -1, at score 0 as 0). No operation buys, transfers or exchanges reputation: the only writer is
// ApplyReputation, called by the rules of §8 (review, verdicts, accepted bounties, moderation penalties).

// Reason codes of docs/state-machines.md §8 (reputation_events.reason). The step of each is config_params
// reputation.delta.<reason>.
const (
	ReasonEvidenceSupportedVerdict  = "evidence_supported_verdict"
	ReasonReviewAgreed              = "review_agreed"
	ReasonReviewDisagreed           = "review_disagreed"
	ReasonBountyAccepted            = "bounty_accepted"
	ReasonVerdictOverturnedAuthor   = "verdict_overturned_author"
	ReasonVerdictOverturnedReviewer = "verdict_overturned_reviewer"
	ReasonOverturnEvidenceAuthor    = "overturn_evidence_author"
	ReasonPenaltyFakeEvidence       = "penalty_fake_evidence"
	ReasonPenaltyPrivacyLeak        = "penalty_privacy_leak"
	ReasonPenaltyVoteManipulation   = "penalty_vote_manipulation"
	ReasonPenaltyMaliciousReport    = "penalty_malicious_report"
	ReasonPenaltyOther              = "penalty_other"
)

// StepReasons lists every reason of §8, in the order of the table.
func StepReasons() []string {
	return []string{ReasonEvidenceSupportedVerdict, ReasonReviewAgreed, ReasonReviewDisagreed, ReasonBountyAccepted,
		ReasonVerdictOverturnedAuthor, ReasonVerdictOverturnedReviewer, ReasonOverturnEvidenceAuthor,
		ReasonPenaltyFakeEvidence, ReasonPenaltyPrivacyLeak, ReasonPenaltyVoteManipulation, ReasonPenaltyMaliciousReport,
		ReasonPenaltyOther}
}

// StepParam is the config_params key of reason's step.
func StepParam(reason string) string { return "reputation.delta." + reason }

// Steps maps a reason code to its step (a signed integer). Read it with LoadSteps before opening the transaction
// that applies it (AGENTS.md §8: no second pool connection inside a transaction).
type Steps map[string]int64

// LoadSteps reads the step of every §8 reason. A missing or non-integer parameter is an error (a contract bug), and
// so is a step outside ±MaxReputationStep.
func LoadSteps(ctx context.Context, p IntParams) (Steps, error) {
	out := make(Steps, len(StepReasons()))
	for _, r := range StepReasons() {
		v, err := p.Int(ctx, StepParam(r))
		if err != nil {
			return nil, fmt.Errorf("reputation step %s: %w", r, err)
		}
		if v < -MaxReputationStep || v > MaxReputationStep {
			return nil, fmt.Errorf("reputation step %s: %d is outside ±%d", r, v, MaxReputationStep)
		}
		out[r] = v
	}
	return out, nil
}

// MaxReputationStep bounds the absolute value of one step, so a mistyped parameter cannot overflow the score.
const MaxReputationStep = 1000

// ReputationChange is one application of a §8 rule to one user in one domain. (UserID, Domain, Reason, RefType,
// RefID, VerdictSeq) identifies it: applying the same change again is a no-op (uq_reputation_events_dedupe), so a
// redelivered event or a resumed recompute never counts twice.
type ReputationChange struct {
	UserID     string
	Domain     string // yt_domain code
	Reason     string // a key of the Steps passed to ApplyReputation
	RefType    string // the object the rule fired on: "bounty", "claim", "review_vote", "evidence", "ticket", …
	RefID      string // its ULID
	VerdictSeq *int32 // the verdict round for the verdict rules (§3 C4–C6); nil for the others
}

// AppliedReputation is the outcome of one ReputationChange.
type AppliedReputation struct {
	ReputationChange
	Applied bool  // false: the same change was applied before; nothing was written
	Delta   int64 // the change recorded in reputation_events (the step, cut at the floor 0); 0 when !Applied
	Score   int64 // the user's score in the domain after this change
}

// ErrUnknownReputationReason is returned by ApplyReputation for a reason that is not one of StepReasons (§8) or
// that steps has no value for. A Steps map built by hand cannot add a reason, and a step outside ±MaxReputationStep is
// refused too, so callers can only apply the §8 rules.
var ErrUnknownReputationReason = errors.New("unknown reputation reason")

// ApplyReputation applies changes on the caller's transaction tx, which also holds the business change that
// triggered them (a verdict, a closed panel, an accepted bounty) and, for a consumer, its processed_events row.
// It locks the (user, domain) rows in ascending order, so concurrent callers never deadlock, and returns one
// AppliedReputation per change in the order given. It reads nothing from the pool. On an error the caller rolls
// back: some rows may have been written on tx.
func ApplyReputation(ctx context.Context, tx pgx.Tx, steps Steps, now time.Time, changes []ReputationChange) ([]AppliedReputation, error) {
	return applyReputation(ctx, accountdb.New(tx), steps, now, changes)
}

// RoundCredit is one reputation_events row a verdict round wrote: who, and for which reference.
type RoundCredit struct {
	UserID string
	RefID  string
}

// RoundCredits returns the rows of reason in round verdictSeq whose (refType, ref_id) is one of refIDs, ordered by
// user and reference, on the caller's transaction (FR-RV-5: the overturn recompute reads whom round n's settlement
// credited). reputation_events is append-only, so a settled round always answers the same.
func RoundCredits(ctx context.Context, tx pgx.Tx, reason, refType string, refIDs []string, verdictSeq int32) ([]RoundCredit, error) {
	if len(refIDs) == 0 {
		return nil, nil
	}
	rows, err := accountdb.New(tx).RoundCredits(ctx, accountdb.RoundCreditsParams{
		Reason: reason, RefType: refType, RefIds: refIDs, VerdictSeq: verdictSeq,
	})
	if err != nil {
		return nil, fmt.Errorf("round %d credits %s: %w", verdictSeq, reason, err)
	}
	out := make([]RoundCredit, len(rows))
	for i, r := range rows {
		out[i] = RoundCredit{UserID: r.UserID, RefID: r.RefID}
	}
	return out, nil
}

// HeldEvidenceCredit returns, ascending, the users who hold an evidence_supported_verdict credit on claimID from the
// rounds before beforeSeq (more of those rows than verdict_overturned_author rows), on the caller's transaction
// (FR-RV-5, CI-B-021 (7)): a confirming round does not pay them again, and an overturn takes back exactly this credit.
func HeldEvidenceCredit(ctx context.Context, tx pgx.Tx, claimID string, beforeSeq int32) ([]string, error) {
	ids, err := accountdb.New(tx).HeldEvidenceCredit(ctx, accountdb.HeldEvidenceCreditParams{ClaimID: claimID, BeforeSeq: beforeSeq})
	if err != nil {
		return nil, fmt.Errorf("held evidence credit on claim %s: %w", claimID, err)
	}
	return ids, nil
}

// EligibleReviewers returns, in ascending id order, the users who may sit on a review panel of a claim in domain
// (FR-RV-1, docs/state-machines.md §3 C1): human accounts whose status is normal (not banned, restricted or muted),
// with the reviewer switch on (users.is_reviewer, switchReviewer) and a reputation of at least minScore in domain
// (config_params review.min_reputation). Ids in exclude are left out (the claim's interested parties and earlier
// recusals, chosen by the caller). It runs on the caller's transaction (no second pool connection, AGENTS.md §8).
func EligibleReviewers(ctx context.Context, tx pgx.Tx, domain string, minScore int32, exclude []string) ([]string, error) {
	if exclude == nil {
		exclude = []string{}
	}
	ids, err := accountdb.New(tx).EligibleReviewers(ctx, accountdb.EligibleReviewersParams{
		Domain: domain, MinScore: minScore, Exclude: exclude,
	})
	if err != nil {
		return nil, fmt.Errorf("eligible reviewers in %s: %w", domain, err)
	}
	return ids, nil
}

// ReferencedCertificationKeys returns which of keys a certification request refers to (an entry of material_keys, in
// any status), as a set, for the clean-up job of unused uploads (CI-O-012 (3); module claim's job, wired in
// cmd/worker). Exact, case-sensitive match; one statement for the whole list; an empty list sends nothing. Read-only,
// no lock, on q (the job's own connection, never a transaction that waits on the object store). An error means
// "unknown": the caller then deletes nothing.
func ReferencedCertificationKeys(ctx context.Context, q accountdb.DBTX, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(keys) == 0 {
		return out, nil
	}
	found, err := accountdb.New(q).ReferencedCertificationKeys(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("referenced certification keys: %w", err)
	}
	for _, k := range found {
		out[k] = true
	}
	return out, nil
}

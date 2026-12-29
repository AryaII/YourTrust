package ledger

// api.go is the only part of this package other modules may use (make lint-deps). It declares the account
// references, the postings of docs/state-machines.md §7 that agent A owns in M1, and the Poster interface.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// AccountKind is ledger_accounts.kind.
type AccountKind string

// Account kinds (docs/state-machines.md §7).
const (
	KindAvailable       AccountKind = "available"
	KindFrozen          AccountKind = "frozen"
	KindPlatformIncome  AccountKind = "platform_income"
	KindPlatformPayable AccountKind = "platform_payable"
	KindSource          AccountKind = "source"
)

// Account names one ledger account. UserID is empty for platform and external accounts.
type Account struct {
	UserID string
	Kind   AccountKind
}

// IsUser reports whether the account belongs to a user (balance must stay >= 0).
func (a Account) IsUser() bool { return a.UserID != "" }

func (a Account) String() string {
	if a.IsUser() {
		return a.UserID + "." + string(a.Kind)
	}
	return string(a.Kind)
}

// Account helpers.
func UserAvailable(userID string) Account { return Account{UserID: userID, Kind: KindAvailable} }
func UserFrozen(userID string) Account    { return Account{UserID: userID, Kind: KindFrozen} }
func PlatformIncome() Account             { return Account{Kind: KindPlatformIncome} }
func Source() Account                     { return Account{Kind: KindSource} }

// Leg moves Amount from From to To: debit From, credit To (credit-normal accounts, docs/conventions.md §3).
type Leg struct {
	From, To Account
	Amount   int64
}

// Posting is one business posting: one ledger_txns row, two entries per leg, one idempotency key.
type Posting struct {
	Key     string // {biz_type}:{biz_id}:{action}
	BizType string // topup | bounty
	RefType string // topup_order | bounty
	RefID   string // the business object (ULID)
	Legs    []Leg
}

// Result of Post. Replayed is true when the key was already posted; nothing was written then.
type Result struct {
	TxnID    string
	Replayed bool
}

// Poster writes postings inside the caller's transaction (the same one as the state change, AGENTS.md §8).
type Poster interface {
	Post(ctx context.Context, tx pgx.Tx, p Posting) (Result, error)
	// PostAll writes the postings of one business step (for example P-SETTLE + P-RELEASE). It locks every account
	// any of them touches in ascending id order before the first one is written, so a step with several postings
	// never locks a lower id after a higher one (AGENTS.md §8). All or nothing: on error nothing is written.
	PostAll(ctx context.Context, tx pgx.Tx, ps []Posting) ([]Result, error)
}

// NewPoster returns the PostgreSQL Poster. Every new posting also writes a ledger.posted outbox row in the same
// transaction; producer is outbox.ProducerServer or outbox.ProducerWorker.
func NewPoster(clk clock.Clock, producer string) Poster {
	return &poster{out: outbox.Writer{Producer: producer, Clock: clk}}
}

// InsufficientFundsError means a user account would go below zero. Callers map it to their own error
// (for example 409 INSUFFICIENT_BALANCE with the caller's own required/available, E1).
type InsufficientFundsError struct {
	Account  Account
	Balance  int64 // balance before the posting
	Required int64 // amount the posting takes out of the account
}

func (e *InsufficientFundsError) Error() string {
	return fmt.Sprintf("insufficient funds on %s: balance %d, required %d", e.Account, e.Balance, e.Required)
}

// The parameters behind Wallet.bounty_fees (CI-C-004 (4)): the same keys module bounty reads when it publishes (B1,
// P-PUBLISH), so the wallet shows exactly what createBounty charges. A test in module bounty pins them to its own.
const (
	ParamBountyPublishFee        = "bounty.publish_fee"
	ParamCompensationPctTaker    = "arbitration.compensation_pct_taker"
	ParamCompensationPctArbiters = "arbitration.compensation_pct_arbitrators"
	ParamCompensationPctPlatform = "arbitration.compensation_pct_platform"
)

// Biz types and ref types used in posting keys and ledger_txns.
const (
	BizTopup  = "topup"
	BizBounty = "bounty"
	BizTip    = "tip"
	BizShop   = "shop"
	RefTopup  = "topup_order"
	RefBounty = "bounty"
	RefTip    = "tip"
	RefShop   = "shop_order"
)

// TipPosting is P-TIP (FR-CL-6): tipper.available → author.available (amount). No reputation effect. Key
// tip:{idem}:pay, where idem is the tips.idem_key of the tip (TipIdem); the ref is the tips row.
func TipPosting(tipID, idem, tipperID, authorID string, amount int64) Posting {
	return Posting{
		Key: BizTip + ":" + idem + ":pay", BizType: BizTip, RefType: RefTip, RefID: tipID,
		Legs: []Leg{{From: UserAvailable(tipperID), To: UserAvailable(authorID), Amount: amount}},
	}
}

// ShopPosting is P-SHOP (FR-AC-4): user.available → platform_income (price), consumption (docs/state-machines.md §7).
// Key shop:{order}:pay; the ref is the shop_orders row.
func ShopPosting(orderID, userID string, price int64) Posting {
	return Posting{
		Key: BizShop + ":" + orderID + ":pay", BizType: BizShop, RefType: RefShop, RefID: orderID,
		Legs: []Leg{{From: UserAvailable(userID), To: PlatformIncome(), Amount: price}},
	}
}

// TipIdem is the {idem} of a tip: the tipper's id and the request's Idempotency-Key, joined by '.'. An
// Idempotency-Key is scoped to its user (docs/conventions.md §6) but tips.idem_key is unique over all users, so two
// users who send the same key never collide (CI-A-016). Neither part contains ':' or '.' (a ULID; [A-Za-z0-9_-]),
// so the posting key keeps its three ':'-separated parts.
func TipIdem(tipperID, idempotencyKey string) string { return tipperID + "." + idempotencyKey }

// ErrEvidenceNotFound is returned by Evidences when the id names no evidence.
var ErrEvidenceNotFound = errors.New("evidence not found")

// EvidenceFacts is what tipEvidence checks about an evidence (CI-A-016 (4)).
type EvidenceFacts struct {
	AuthorID       string
	EvidenceFolded bool // the evidence is folded → 409 CLAIM_FOLDED
	ClaimFolded    bool // its claim is folded → 409 CLAIM_FOLDED
	AuthorBanned   bool // users.status = 'banned' → 403 FORBIDDEN, reason author_not_tippable
	AuthorAI       bool // users.kind = 'ai' → 403 FORBIDDEN, reason author_not_tippable
}

// Evidences reads module claim's evidences (and the claim and author behind each) for the tip and the
// reconciliation. The tables belong to module claim (B); cmd/ passes the implementation in (cmd/internal/adapters).
// Every method runs on the caller's transaction, so it never takes a second pool connection (AGENTS.md §8).
type Evidences interface {
	// ForTip returns the facts of the evidence and keeps the evidence, its claim and its author locked FOR SHARE
	// until tx ends, so a fold or a ban cannot commit between the check and the posting. Unknown id →
	// ErrEvidenceNotFound.
	ForTip(ctx context.Context, tx pgx.Tx, evidenceID string) (EvidenceFacts, error)
	// Authors returns evidence id → author id (the reconciliation's receiver check, CI-A-019 (2)); an unknown id is
	// absent from the map. Read-only, no lock.
	Authors(ctx context.Context, tx pgx.Tx, evidenceIDs []string) (map[string]string, error)
}

// DBTX is what TipTotals reads with: a pool, a connection or the caller's transaction.
type DBTX interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// TipTotals returns Σ tip amounts per evidence id (Evidence.tips_total) in one query on q; an evidence without a tip
// is absent from the map (its total is 0). Read-only, for module claim's evidence list (through cmd/api, CI-A-016).
func TipTotals(ctx context.Context, q DBTX, evidenceIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(evidenceIDs))
	if len(evidenceIDs) == 0 {
		return out, nil
	}
	rows, err := ledgerdb.New(q).TipTotals(ctx, evidenceIDs)
	if err != nil {
		return nil, fmt.Errorf("tip totals: %w", err)
	}
	for _, r := range rows {
		out[r.EvidenceID] = r.Total
	}
	return out, nil
}

// TopupPosting is P-TOPUP: source → user.available (points). Key topup:{order}:credit.
func TopupPosting(orderID, userID string, points int64) Posting {
	return Posting{
		Key: BizTopup + ":" + orderID + ":credit", BizType: BizTopup, RefType: RefTopup, RefID: orderID,
		Legs: []Leg{{From: Source(), To: UserAvailable(userID), Amount: points}},
	}
}

// CompensationHold is T = floor(reward × pct / 100), integer arithmetic only (docs/conventions.md §3).
func CompensationHold(reward, pct int64) int64 { return reward * pct / 100 }

// PublishPosting is P-PUBLISH: poster.available → poster.frozen (reward); poster.available → platform_income (fee);
// and, for mode=human only (hold > 0), poster.available → poster.frozen (hold). Key bounty:{id}:publish.
func PublishPosting(bountyID, posterID string, reward, fee, hold int64) Posting {
	legs := []Leg{{From: UserAvailable(posterID), To: UserFrozen(posterID), Amount: reward}}
	if fee > 0 {
		legs = append(legs, Leg{From: UserAvailable(posterID), To: PlatformIncome(), Amount: fee})
	}
	if hold > 0 {
		legs = append(legs, Leg{From: UserAvailable(posterID), To: UserFrozen(posterID), Amount: hold})
	}
	return bountyPosting(bountyID, "publish", legs)
}

// SettlePosting is P-SETTLE: poster.frozen → taker.available (reward). Key bounty:{id}:settle.
func SettlePosting(bountyID, posterID, takerID string, reward int64) Posting {
	return bountyPosting(bountyID, "settle", []Leg{{From: UserFrozen(posterID), To: UserAvailable(takerID), Amount: reward}})
}

// RefundPosting is P-REFUND: poster.frozen → poster.available (reward); the fee is never returned. Key bounty:{id}:refund.
func RefundPosting(bountyID, posterID string, reward int64) Posting {
	return bountyPosting(bountyID, "refund", []Leg{{From: UserFrozen(posterID), To: UserAvailable(posterID), Amount: reward}})
}

// ReleasePosting is P-RELEASE: poster.frozen → poster.available (hold). Key bounty:{id}:hold_release.
// ok is false when there is nothing to release (hold_state 'none', mode=ai): the caller skips the posting.
func ReleasePosting(bountyID, posterID string, hold int64) (p Posting, ok bool) {
	if hold <= 0 {
		return Posting{}, false
	}
	return bountyPosting(bountyID, "hold_release", []Leg{{From: UserFrozen(posterID), To: UserAvailable(posterID), Amount: hold}}), true
}

// CompensationSplit is how P-COMPENSATE divides the hold (docs/conventions.md §3): Taker to the taker, Each to each
// of the three arbitrators, Platform to platform_income. Taker + 3×Each + Platform = the hold, exactly.
type CompensationSplit struct {
	Taker, Each, Platform int64
}

// Total is the amount the split takes out of the poster's frozen account: the whole hold.
func (c CompensationSplit) Total() int64 { return c.Taker + 3*c.Each + c.Platform }

// ErrCompensationInput: CompensationShares was given a reward that is not positive, a negative hold or a percentage
// outside 0..100.
var ErrCompensationInput = errors.New("compensation: bad input")

// CompensationShares is the split of conventions §3 for reward F, the stored hold and the percentages in force at
// payout (pctTaker: arbitration.compensation_pct_taker, 10; pctArbitrators: the share of all three arbitrators,
// arbitration.compensation_pct_arbitrators, 9). Integer arithmetic only, floor everywhere, clamped to the hold:
//
//	taker    = min(floor(F×pctTaker/100), hold)
//	each     = min(floor(F×pctArbitrators/300), floor((hold − taker)/3))
//	platform = hold − taker − 3×each   (never negative: it takes every remainder)
//
// F=200, hold 40 → 20 + 3×6 + 2; F=150, hold 30 → 15 + 3×4 + 3.
func CompensationShares(reward, hold, pctTaker, pctArbitrators int64) (CompensationSplit, error) {
	if reward <= 0 || hold < 0 || pctTaker < 0 || pctTaker > 100 || pctArbitrators < 0 || pctArbitrators > 100 {
		return CompensationSplit{}, fmt.Errorf("%w: reward %d, hold %d, pct %d/%d", ErrCompensationInput, reward, hold, pctTaker, pctArbitrators)
	}
	taker := min(reward*pctTaker/100, hold)
	each := min(reward*pctArbitrators/300, (hold-taker)/3)
	return CompensationSplit{Taker: taker, Each: each, Platform: hold - taker - 3*each}, nil
}

// CompensatePosting is P-COMPENSATE (B14, outcome taker): poster.frozen → taker.available (Taker); poster.frozen →
// arbitrator_i.available (Each) for each of the three arbitrators; poster.frozen → platform_income (Platform). A leg
// of 0 points is left out (a small reward can give the arbitrators 0 each). Key bounty:{id}:compensate. The caller
// passes three distinct arbitrators who are neither the poster nor the taker (A2's exclusions).
func CompensatePosting(bountyID, posterID, takerID string, arbitrators [3]string, s CompensationSplit) Posting {
	var legs []Leg
	add := func(to Account, amount int64) {
		if amount > 0 {
			legs = append(legs, Leg{From: UserFrozen(posterID), To: to, Amount: amount})
		}
	}
	add(UserAvailable(takerID), s.Taker)
	for _, a := range arbitrators {
		add(UserAvailable(a), s.Each)
	}
	add(PlatformIncome(), s.Platform)
	return bountyPosting(bountyID, "compensate", legs)
}

// MediationSplit is how P-MEDIATE divides the frozen reward of a mediated bounty (docs/conventions.md §3): Taker to
// the taker, Poster back to the poster. Taker + Poster = the reward, exactly.
type MediationSplit struct {
	Taker, Poster int64
}

// ErrMediationInput: MediationShares was given a reward that is not positive or a ratio outside 0..100.
var ErrMediationInput = errors.New("mediation: bad input")

// MediationShares is the mediated split of conventions §3 for reward F and the ratio of the accepted round (70, 60
// or 50, % to the taker): taker = floor(F × ratio / 100), poster = F − taker. Integer arithmetic only.
// F=15, ratio 70 → 10 + 5; F=10001 is outside the reward range but still splits exactly.
func MediationShares(reward, ratio int64) (MediationSplit, error) {
	if reward <= 0 || ratio < 0 || ratio > 100 {
		return MediationSplit{}, fmt.Errorf("%w: reward %d, ratio %d", ErrMediationInput, reward, ratio)
	}
	taker := reward * ratio / 100
	return MediationSplit{Taker: taker, Poster: reward - taker}, nil
}

// MediatePosting is P-MEDIATE (B16, outcome mediated): poster.frozen → taker.available (Taker); poster.frozen →
// poster.available (Poster). A leg of 0 points is left out. Key bounty:{id}:mediate. The hold is not part of it: B16
// releases it with P-RELEASE.
func MediatePosting(bountyID, posterID, takerID string, s MediationSplit) Posting {
	var legs []Leg
	if s.Taker > 0 {
		legs = append(legs, Leg{From: UserFrozen(posterID), To: UserAvailable(takerID), Amount: s.Taker})
	}
	if s.Poster > 0 {
		legs = append(legs, Leg{From: UserFrozen(posterID), To: UserAvailable(posterID), Amount: s.Poster})
	}
	return bountyPosting(bountyID, "mediate", legs)
}

func bountyPosting(bountyID, action string, legs []Leg) Posting {
	return Posting{Key: BizBounty + ":" + bountyID + ":" + action, BizType: BizBounty, RefType: RefBounty, RefID: bountyID, Legs: legs}
}

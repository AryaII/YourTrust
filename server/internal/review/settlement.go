package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// ── Reputation settlement of a final verdict (FR-RV-4, docs/state-machines.md §8) ──

// Reference types of the verdict rules in reputation_events (ref_type, ref_id).
const (
	RefTypeClaim      = "claim"       // evidence_supported_verdict: one per author and claim, ref_id = claim id
	RefTypeReviewVote = "review_vote" // review_agreed / review_disagreed: ref_id = review_votes.id
)

// PanelVote is one cast vote of the panel that made a verdict.
type PanelVote struct {
	ID         string // review_votes.id
	ReviewerID string
	Decision   string // supported | refuted | insufficient
}

// SettleInput is what one settlement judges.
type SettleInput struct {
	ClaimID    string
	Domain     string
	Verdict    string // supported | refuted
	VerdictSeq int32
	Evidence   []claim.SettlementItem // active items up to the end of the observation
	Votes      []PanelVote            // the cast votes of the deciding panel
	// Held are the authors who still hold evidence_supported_verdict on this claim from an earlier round that
	// confirmed the same verdict: they are not paid again (CI-B-021 (7); otherwise any new item would let an author
	// farm +3 per confirming round).
	Held []string
}

// stanceOf is the evidence stance that supports a verdict.
var stanceOf = map[string]string{DecisionSupported: "support", DecisionRefuted: "refute"}

// SettleChanges applies the C4 rules of §8 to in:
//   - evidence_supported_verdict (+3): every author of an active evidence item whose stance supports the verdict
//     (support for supported, refute for refuted), once per author and claim however many items they wrote (ref
//     claim; CI-B-020 (1));
//   - review_agreed (+2) / review_disagreed (−1): every reviewer who voted on the deciding panel, by whether the vote
//     equals the verdict (an insufficient vote differs; ref review_vote). A recused reviewer did not vote and gets
//     nothing. After C9 the verdict is the dissenter's, so the dissenter agrees and the two others differ.
//
// Every change carries the round (verdict_seq), so applying the same settlement again writes nothing
// (uq_reputation_events_dedupe) and a later round (C6) is a new set of events. The order is deterministic.
func SettleChanges(in SettleInput) []account.ReputationChange {
	seq := in.VerdictSeq
	var out []account.ReputationChange
	want := stanceOf[in.Verdict]
	authors := map[string]bool{}
	held := make(map[string]bool, len(in.Held))
	for _, h := range in.Held {
		held[h] = true
	}
	for _, e := range in.Evidence {
		if want != "" && e.Stance == want && !held[e.AuthorID] {
			authors[e.AuthorID] = true
		}
	}
	sorted := make([]string, 0, len(authors))
	for a := range authors {
		sorted = append(sorted, a)
	}
	sort.Strings(sorted)
	for _, a := range sorted {
		out = append(out, account.ReputationChange{
			UserID: a, Domain: in.Domain, Reason: account.ReasonEvidenceSupportedVerdict, RefType: RefTypeClaim,
			RefID: in.ClaimID, VerdictSeq: &seq,
		})
	}
	votes := append([]PanelVote(nil), in.Votes...)
	sort.Slice(votes, func(i, j int) bool { return votes[i].ReviewerID < votes[j].ReviewerID })
	for _, v := range votes {
		reason := account.ReasonReviewDisagreed
		if v.Decision == in.Verdict {
			reason = account.ReasonReviewAgreed
		}
		out = append(out, account.ReputationChange{
			UserID: v.ReviewerID, Domain: in.Domain, Reason: reason, RefType: RefTypeReviewVote, RefID: v.ID,
			VerdictSeq: &seq,
		})
	}
	return out
}

// Settlement outcomes (logged).
const (
	SettleApplied    = "applied"    // the changes were applied (or had been: the dedupe index made them no-ops)
	SettleDuplicate  = "duplicate"  // this event was handled before (processed_events)
	SettleSuperseded = "superseded" // the claim is in a later round: that round's C6 settled this one (FR-RV-5)
)

// SettleResult is the outcome of one settlement.
type SettleResult struct {
	Outcome string
	Applied []account.AppliedReputation
}

// errSettlement marks a request that can never be settled (a dead letter, not a retry).
var errSettlement = errors.New("reputation settlement")

// Settle handles one reputation.settlement_requested event: in one transaction the processed_events row of
// (group, eventID) and the §8 changes of (claimID, verdictSeq). A redelivered event finds its processed_events row
// and writes nothing; a second event with the same key (an outbox replay) applies changes that already exist, which
// uq_reputation_events_dedupe turns into no-ops. So the settlement counts once per (claim_id, verdict_seq) however
// often it is requested. Steps are read before the transaction (AGENTS.md §8).
func (s *Service) Settle(ctx context.Context, group string, eventID uuid.UUID, claimID string, verdictSeq int32) (SettleResult, error) {
	steps, err := account.LoadSteps(ctx, s.Params)
	if err != nil {
		return SettleResult{}, err
	}
	now := s.now()
	var res SettleResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = SettleResult{}
		n, err := reviewdb.New(tx).MarkSettlementProcessed(ctx, reviewdb.MarkSettlementProcessedParams{
			ConsumerGroup: group, EventID: eventID, Now: now,
		})
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if n == 0 {
			res.Outcome = SettleDuplicate
			return nil
		}
		res, err = s.settleTx(ctx, tx, steps, claimID, verdictSeq)
		return err
	})
	if err != nil {
		return SettleResult{}, err
	}
	return res, nil
}

// settleTx applies the settlement of round verdictSeq of claimID on tx. The claim is held FOR SHARE (claim.Verdicts.
// Settle), so no transition commits between reading the verdict and writing the reputation; the round must be the
// claim's current one and final. A later round means the claim was reopened (C6), whose transaction settled this
// round first (FR-RV-5): nothing to do.
func (s *Service) settleTx(ctx context.Context, tx pgx.Tx, steps account.Steps, claimID string, verdictSeq int32) (SettleResult, error) {
	f, err := s.Claims.Settle(ctx, tx, claimID)
	if errors.Is(err, claim.ErrNotFound) {
		return SettleResult{}, fmt.Errorf("%w: claim %s not found", errSettlement, claimID)
	}
	if err != nil {
		return SettleResult{}, err
	}
	if superseded, err := checkRound(f, claimID, verdictSeq); err != nil || superseded {
		return SettleResult{Outcome: SettleSuperseded}, err
	}
	changes, _, err := s.roundChanges(ctx, tx, f)
	if err != nil {
		return SettleResult{}, err
	}
	applied, err := account.ApplyReputation(ctx, tx, steps, s.now(), changes)
	if err != nil {
		return SettleResult{}, err
	}
	return SettleResult{Outcome: SettleApplied, Applied: applied}, nil
}

// checkRound tells whether the claim f (read by claim.Verdicts.Settle) can settle round verdictSeq: superseded when
// the claim is in a later round (that round's C6 settled this one, FR-RV-5); a permanent errSettlement for a round the
// claim never reached or one that is not final.
func checkRound(f claim.Settlement, claimID string, verdictSeq int32) (superseded bool, err error) {
	switch {
	case f.VerdictSeq > verdictSeq:
		return true, nil
	case f.VerdictSeq < verdictSeq:
		return false, fmt.Errorf("%w: claim %s is in round %d, not %d", errSettlement, claimID, f.VerdictSeq, verdictSeq)
	case f.VerdictState != claim.VerdictFinal || f.Verdict == nil:
		return false, fmt.Errorf("%w: claim %s round %d is %s, not final", errSettlement, claimID, verdictSeq, f.VerdictState)
	}
	return false, nil
}

// roundChanges returns the §8 changes of the final round of the claim f (read by claim.Verdicts.Settle on tx): C4's
// rules (SettleChanges) and, when the round overturned the verdict of the round before (§3 C6, FR-RV-5), the overturn
// rules (OverturnChanges) after them. overturned tells which.
func (s *Service) roundChanges(ctx context.Context, tx pgx.Tx, f claim.Settlement) (changes []account.ReputationChange, overturned bool, err error) {
	q := reviewdb.New(tx)
	panels, err := q.LatestClosedPanel(ctx, f.ClaimID)
	if err != nil {
		return nil, false, fmt.Errorf("deciding panel: %w", err)
	}
	if len(panels) == 0 {
		return nil, false, fmt.Errorf("%w: final claim %s has no closed panel", errSettlement, f.ClaimID)
	}
	rows, err := q.PanelVotes(ctx, panels[0])
	if err != nil {
		return nil, false, fmt.Errorf("panel votes: %w", err)
	}
	var votes []PanelVote
	for _, r := range rows {
		if r.Status == "voted" && r.Decision != nil {
			votes = append(votes, PanelVote{ID: r.ID, ReviewerID: r.ReviewerID, Decision: *r.Decision})
		}
	}
	in := SettleInput{
		ClaimID: f.ClaimID, Domain: f.Domain, Verdict: *f.Verdict, VerdictSeq: f.VerdictSeq, Evidence: f.Evidence,
		Votes: votes,
	}
	if f.VerdictSeq == 0 {
		return SettleChanges(in), false, nil
	}
	prev, err := s.previousRound(ctx, tx, f.ClaimID, f.VerdictSeq-1)
	if err != nil {
		return nil, false, err
	}
	// The authors who hold evidence_supported_verdict on this claim from the rounds before (credited and never taken
	// back): a confirming round does not pay them again; an overturn takes back exactly that credit (CI-B-021 (7)).
	held, err := account.HeldEvidenceCredit(ctx, tx, f.ClaimID, f.VerdictSeq)
	if err != nil {
		return nil, false, err
	}
	if prev.Verdict == *f.Verdict {
		in.Held = held
		return SettleChanges(in), false, nil
	}
	prev.Authors = held
	changes = SettleChanges(in)
	return append(changes, OverturnChanges(OverturnInput{
		ClaimID: f.ClaimID, Domain: f.Domain, Verdict: *f.Verdict, VerdictSeq: f.VerdictSeq, Previous: prev,
		Evidence: f.Evidence,
	})...), true, nil
}

// PreviousRound is what the settlement of an earlier round credited: the facts an overturn takes back.
type PreviousRound struct {
	PanelID   string      // the deciding panel
	Verdict   string      // the round's final verdict
	Authors   []string    // the authors holding evidence_supported_verdict on the claim (account.HeldEvidenceCredit)
	Agreed    []PanelVote // review_agreed: the deciding panel's votes for that verdict
	DecidedAt time.Time   // when the deciding panel closed (closed_at)
}

// previousRound reads round seq of claimID, which ended final, from the panels (CI-B-021 (4), CI-B-026 (1)): the
// deciding panel is the round's newest closed panel (RoundDecidingPanel); its verdict is its dissenter's vote when a
// review arbitration upheld the dissent (C9 wrote dissent_upheld_at), otherwise what its votes decided (Decide: C2);
// the agreed votes are those equal to the verdict, and the cut-off is its closed_at (also after C9: CI-B-021 (3), kept
// by CI-B-026 (1)). Authors is filled by the caller (account.HeldEvidenceCredit). Only a round whose panels were
// opened before migration 0014 (verdict_seq NULL: nothing is found on the panels) still reads the settlement round seq
// wrote (previousRoundFromLedger; the settlement of round seq has always run before round seq+1 exists, because C6
// settles it on its own transaction). A panel flipped by C9 before migration 0017 has no dissent_upheld_at and is
// read as its majority (dev data only; README).
//
// A deciding panel whose votes make no verdict is a permanent errSettlement.
func (s *Service) previousRound(ctx context.Context, tx pgx.Tx, claimID string, seq int32) (PreviousRound, error) {
	q := reviewdb.New(tx)
	panels, err := q.RoundDecidingPanel(ctx, reviewdb.RoundDecidingPanelParams{ClaimID: claimID, VerdictSeq: seq})
	if err != nil {
		return PreviousRound{}, fmt.Errorf("deciding panel of round %d: %w", seq, err)
	}
	if len(panels) == 0 {
		return s.previousRoundFromLedger(ctx, tx, claimID, seq)
	}
	p := panels[0]
	rows, err := q.PanelVotes(ctx, p.ID)
	if err != nil {
		return PreviousRound{}, fmt.Errorf("panel votes: %w", err)
	}
	decisions := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Status == "voted" && r.Decision != nil {
			decisions[r.ReviewerID] = *r.Decision
		}
	}
	verdict := Decide(decisions).Result
	if p.DissentUpheldAt != nil && p.DissentDecision != nil { // C9: the dissenter's vote is the verdict
		verdict = *p.DissentDecision
	}
	if verdict != DecisionSupported && verdict != DecisionRefuted {
		return PreviousRound{}, fmt.Errorf("%w: claim %s round %d: deciding panel %s made no verdict", errSettlement, claimID, seq, p.ID)
	}
	if p.ClosedAt == nil {
		return PreviousRound{}, fmt.Errorf("%w: claim %s round %d: closed panel %s has no closed_at", errSettlement, claimID, seq, p.ID)
	}
	out := PreviousRound{PanelID: p.ID, Verdict: verdict, DecidedAt: *p.ClosedAt}
	for _, r := range rows { // PanelVotes orders by reviewer_id, as previousRoundFromLedger's credits are
		if r.Status == "voted" && r.Decision != nil && *r.Decision == verdict {
			out.Agreed = append(out.Agreed, PanelVote{ID: r.ID, ReviewerID: r.ReviewerID, Decision: *r.Decision})
		}
	}
	return out, nil
}

// previousRoundFromLedger is the reading before migration 0014, kept for the case previousRound names: the
// review_agreed rows of round seq on the claim's votes name the deciding panel and its verdict (a final round always
// has at least one: C2 needs two equal votes, and after C9 the dissenter's vote is the verdict); DecidedAt is that
// panel's newest vote, which for a panel closed after migration 0014 equals its closed_at (the last vote closes the
// panel at the same instant), while the closed_at back-filled for older panels is updated_at, set by the touch trigger
// from the database clock. reputation_events is append-only, so the answer is the round as it was settled. No row → a permanent errSettlement.
func (s *Service) previousRoundFromLedger(ctx context.Context, tx pgx.Tx, claimID string, seq int32) (PreviousRound, error) {
	cast, err := reviewdb.New(tx).ClaimCastVotes(ctx, claimID)
	if err != nil {
		return PreviousRound{}, fmt.Errorf("claim votes: %w", err)
	}
	byID := make(map[string]reviewdb.ClaimCastVotesRow, len(cast))
	voteIDs := make([]string, len(cast))
	for i, v := range cast {
		byID[v.ID], voteIDs[i] = v, v.ID
	}
	agreed, err := account.RoundCredits(ctx, tx, account.ReasonReviewAgreed, RefTypeReviewVote, voteIDs, seq)
	if err != nil {
		return PreviousRound{}, err
	}
	if len(agreed) == 0 {
		return PreviousRound{}, fmt.Errorf("%w: claim %s round %d has no settled review_agreed row", errSettlement, claimID, seq)
	}
	first := byID[agreed[0].RefID]
	out := PreviousRound{PanelID: first.PanelID, Verdict: first.Decision}
	for _, a := range agreed {
		v := byID[a.RefID]
		if v.Decision != first.Decision || v.PanelID != first.PanelID {
			return PreviousRound{}, fmt.Errorf("%w: claim %s round %d: agreed votes of two verdicts or panels", errSettlement, claimID, seq)
		}
		out.Agreed = append(out.Agreed, PanelVote{ID: v.ID, ReviewerID: v.ReviewerID, Decision: v.Decision})
	}
	for _, v := range cast {
		if v.PanelID == first.PanelID && v.VotedAt.After(out.DecidedAt) {
			out.DecidedAt = v.VotedAt
		}
	}
	return out, nil
}

// OverturnInput is what the overturn rules judge: the new final round and the round it overturned.
type OverturnInput struct {
	ClaimID    string
	Domain     string
	Verdict    string // the new verdict
	VerdictSeq int32  // the new round
	Previous   PreviousRound
	Evidence   []claim.SettlementItem // the new round's active items up to its cut-off
}

// OverturnChanges applies the overturn rules of §8 (FR-RV-5), all keyed by the new round, so the old round's events
// stay as they are and a repeat writes nothing:
//   - verdict_overturned_author (−3): every author who holds evidence_supported_verdict on the claim (credited in an
//     earlier round and never taken back; one row per author, ref claim);
//   - verdict_overturned_reviewer (−2): every reviewer whose vote the overturned round credited with review_agreed
//     (ref review_vote: that old vote);
//   - overturn_evidence_author (+3): every author of an active item with the new verdict's stance created after the
//     overturned verdict was made (its deciding panel closed), once per author (ref claim).
//
// The order is deterministic.
func OverturnChanges(in OverturnInput) []account.ReputationChange {
	seq := in.VerdictSeq
	var out []account.ReputationChange
	add := func(user, reason, refType, refID string) {
		out = append(out, account.ReputationChange{
			UserID: user, Domain: in.Domain, Reason: reason, RefType: refType, RefID: refID, VerdictSeq: &seq,
		})
	}
	for _, a := range sortedSet(in.Previous.Authors) {
		add(a, account.ReasonVerdictOverturnedAuthor, RefTypeClaim, in.ClaimID)
	}
	agreed := append([]PanelVote(nil), in.Previous.Agreed...)
	sort.Slice(agreed, func(i, j int) bool { return agreed[i].ReviewerID < agreed[j].ReviewerID })
	for _, v := range agreed {
		add(v.ReviewerID, account.ReasonVerdictOverturnedReviewer, RefTypeReviewVote, v.ID)
	}
	want := stanceOf[in.Verdict]
	var newAuthors []string
	for _, e := range in.Evidence {
		if want != "" && e.Stance == want && e.CreatedAt.After(in.Previous.DecidedAt) {
			newAuthors = append(newAuthors, e.AuthorID)
		}
	}
	for _, a := range sortedSet(newAuthors) {
		add(a, account.ReasonOverturnEvidenceAuthor, RefTypeClaim, in.ClaimID)
	}
	return out
}

// sortedSet returns the distinct strings of in, ascending.
func sortedSet(in []string) []string {
	set := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !set[s] {
			set[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Recompute handles a reputation.settlement_requested of kind recompute (an overturned verdict, FR-RV-5) in batches
// per user: it reads the round's changes in one transaction (roundChanges), applies each user's changes in a
// transaction of their own (the claim held FOR SHARE, the round checked again), and writes the processed_events row
// last. It can stop anywhere: a run that died after n users is redelivered, the changes of those n users are already
// in reputation_events and uq_reputation_events_dedupe turns them into no-ops, and the rest is applied, so the totals
// are those of one uninterrupted run. A user's changes are always applied together and in the same order, so the
// floor at 0 gives the same deltas. When C6 moves the claim on meanwhile, its transaction settled the whole round:
// the recompute stops there (superseded).
func (s *Service) Recompute(ctx context.Context, group string, eventID uuid.UUID, claimID string, verdictSeq int32) (SettleResult, error) {
	steps, err := account.LoadSteps(ctx, s.Params)
	if err != nil {
		return SettleResult{}, err
	}
	done, err := reviewdb.New(s.Pool).SettlementProcessed(ctx, reviewdb.SettlementProcessedParams{ConsumerGroup: group, EventID: eventID})
	if err != nil {
		return SettleResult{}, fmt.Errorf("processed_events: %w", err)
	}
	if done {
		return SettleResult{Outcome: SettleDuplicate}, nil
	}
	var changes []account.ReputationChange
	superseded := false
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		f, err := s.Claims.Settle(ctx, tx, claimID)
		if errors.Is(err, claim.ErrNotFound) {
			return fmt.Errorf("%w: claim %s not found", errSettlement, claimID)
		}
		if err != nil {
			return err
		}
		if superseded, err = checkRound(f, claimID, verdictSeq); err != nil || superseded {
			return err
		}
		changes, _, err = s.roundChanges(ctx, tx, f)
		return err
	})
	if err != nil {
		return SettleResult{}, err
	}
	res := SettleResult{Outcome: SettleApplied}
	for i, batch := range byUser(changes) {
		if superseded {
			break
		}
		err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			f, err := s.Claims.Settle(ctx, tx, claimID)
			if err != nil {
				return err
			}
			if superseded, err = checkRound(f, claimID, verdictSeq); err != nil || superseded {
				return err
			}
			applied, err := account.ApplyReputation(ctx, tx, steps, s.now(), batch)
			res.Applied = append(res.Applied, applied...)
			return err
		})
		if err != nil {
			return SettleResult{}, err
		}
		if s.afterBatch != nil {
			if err := s.afterBatch(i + 1); err != nil {
				return SettleResult{}, err
			}
		}
	}
	if superseded {
		res = SettleResult{Outcome: SettleSuperseded}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := reviewdb.New(tx).MarkSettlementProcessed(ctx, reviewdb.MarkSettlementProcessedParams{
			ConsumerGroup: group, EventID: eventID, Now: s.now(),
		})
		return err
	})
	if err != nil {
		return SettleResult{}, fmt.Errorf("processed_events: %w", err)
	}
	return res, nil
}

// byUser splits changes into one batch per user, users ascending, each batch in the order of changes.
func byUser(changes []account.ReputationChange) [][]account.ReputationChange {
	idx := map[string]int{}
	var users []string
	for _, c := range changes {
		if _, ok := idx[c.UserID]; !ok {
			idx[c.UserID] = 0
			users = append(users, c.UserID)
		}
	}
	sort.Strings(users)
	for i, u := range users {
		idx[u] = i
	}
	out := make([][]account.ReputationChange, len(users))
	for _, c := range changes {
		out[idx[c.UserID]] = append(out[idx[c.UserID]], c)
	}
	return out
}

// Settler is the reputation-settler consumer (events/topics.yaml, claim.events): it settles every
// reputation.settlement_requested and skips the other events of the topic.
type Settler struct {
	Svc   *Service
	Group string // "" = GroupReputationSettler
}

type settlementEnvelope struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	Payload   struct {
		ClaimID    string `json:"claim_id"`
		VerdictSeq *int64 `json:"verdict_seq"`
		Kind       string `json:"kind"`
	} `json:"payload"`
}

// Handle implements kafka.Handler. A malformed request, or one that can never be settled (unknown claim, a round the
// claim never reached, a round that is not final), is permanent and dead-lettered; a database error is returned so
// the consumer retries. Logs carry ids and counts only, never a vote (AGENTS.md §8).
func (h *Settler) Handle(ctx context.Context, r kafka.Record) error {
	var env settlementEnvelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return kafka.Permanent(errors.New("reputation-settler: envelope is not JSON"))
	}
	if env.EventType != "reputation.settlement_requested" {
		return nil
	}
	eventID, err := uuid.Parse(env.EventID)
	if err != nil {
		return kafka.Permanent(fmt.Errorf("reputation-settler: event_id %q is not a UUID", env.EventID))
	}
	p := env.Payload
	switch {
	case !ids.ValidULID(p.ClaimID):
		return kafka.Permanent(fmt.Errorf("reputation-settler: claim_id %q is not a ULID", p.ClaimID))
	case p.VerdictSeq == nil || *p.VerdictSeq < 0 || *p.VerdictSeq > math.MaxInt32:
		return kafka.Permanent(fmt.Errorf("reputation-settler: bad verdict_seq for claim %s", p.ClaimID))
	case p.Kind != SettleKindSettle && p.Kind != SettleKindRecompute:
		return kafka.Permanent(fmt.Errorf("reputation-settler: kind %q", p.Kind))
	}
	group := h.Group
	if group == "" {
		group = GroupReputationSettler
	}
	settle := h.Svc.Settle
	if p.Kind == SettleKindRecompute {
		settle = h.Svc.Recompute // an overturn: batched per user, resumable (FR-RV-5)
	}
	res, err := settle(ctx, group, eventID, p.ClaimID, int32(*p.VerdictSeq)) //nolint:gosec // checked above
	if errors.Is(err, errSettlement) {
		return kafka.Permanent(err)
	}
	if err != nil {
		return err
	}
	applied := 0
	for _, a := range res.Applied {
		if a.Applied {
			applied++
		}
	}
	if h.Svc.Log != nil {
		h.Svc.Log.InfoContext(ctx, "reputation settlement", "claim_id", p.ClaimID, "verdict_seq", *p.VerdictSeq,
			"kind", p.Kind, "outcome", res.Outcome, "changes", len(res.Applied), "applied", applied)
	}
	return nil
}

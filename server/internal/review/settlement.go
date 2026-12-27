package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"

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
	for _, e := range in.Evidence {
		if want != "" && e.Stance == want {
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
	switch {
	case f.VerdictSeq > verdictSeq:
		return SettleResult{Outcome: SettleSuperseded}, nil
	case f.VerdictSeq < verdictSeq:
		return SettleResult{}, fmt.Errorf("%w: claim %s is in round %d, not %d", errSettlement, claimID, f.VerdictSeq, verdictSeq)
	case f.VerdictState != claim.VerdictFinal || f.Verdict == nil:
		return SettleResult{}, fmt.Errorf("%w: claim %s round %d is %s, not final", errSettlement, claimID, verdictSeq, f.VerdictState)
	}
	q := reviewdb.New(tx)
	panels, err := q.LatestClosedPanel(ctx, claimID)
	if err != nil {
		return SettleResult{}, fmt.Errorf("deciding panel: %w", err)
	}
	if len(panels) == 0 {
		return SettleResult{}, fmt.Errorf("%w: final claim %s has no closed panel", errSettlement, claimID)
	}
	rows, err := q.PanelVotes(ctx, panels[0])
	if err != nil {
		return SettleResult{}, fmt.Errorf("panel votes: %w", err)
	}
	var votes []PanelVote
	for _, r := range rows {
		if r.Status == "voted" && r.Decision != nil {
			votes = append(votes, PanelVote{ID: r.ID, ReviewerID: r.ReviewerID, Decision: *r.Decision})
		}
	}
	changes := SettleChanges(SettleInput{
		ClaimID: claimID, Domain: f.Domain, Verdict: *f.Verdict, VerdictSeq: verdictSeq, Evidence: f.Evidence,
		Votes: votes,
	})
	applied, err := account.ApplyReputation(ctx, tx, steps, s.now(), changes)
	if err != nil {
		return SettleResult{}, err
	}
	return SettleResult{Outcome: SettleApplied, Applied: applied}, nil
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
	case p.Kind == SettleKindRecompute:
		// The overturn rules come with FR-RV-5 and nothing emits recompute yet. Settling it by the C4 rules would take
		// the dedupe keys of the right rows, so it goes to the DLQ, to be replayed (make dlq-replay) once built.
		return kafka.Permanent(fmt.Errorf("reputation-settler: kind recompute is not built yet (FR-RV-5), claim %s", p.ClaimID))
	case p.Kind != SettleKindSettle:
		return kafka.Permanent(fmt.Errorf("reputation-settler: kind %q", p.Kind))
	}
	group := h.Group
	if group == "" {
		group = GroupReputationSettler
	}
	res, err := h.Svc.Settle(ctx, group, eventID, p.ClaimID, int32(*p.VerdictSeq)) //nolint:gosec // checked above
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

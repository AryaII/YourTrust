package bounty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// EventStatusChanged is the domain event of every transition after B1 (B1 writes bounty.published, CI-042).
const EventStatusChanged = "bounty.status_changed"

// Hold states (bounties.hold_state).
const (
	HoldNone     = "none"
	HoldHeld     = "held"
	HoldReleased = "released"
	HoldConsumed = "consumed"
)

// errVersionConflict: the conditional UPDATE matched no row. Callers lock the row first (LockBounty), so this only
// fires when a caller forgot to; wording is a draft (docs/contract-issues.md CI-038 lists the drafts).
var errVersionConflict = yterr.New(http.StatusConflict, oapi.VERSIONCONFLICT, "数据已被更新，请刷新后重试")

// statusChangedPayload is the bounty.status_changed payload (additionalProperties: false).
type statusChangedPayload struct {
	BountyID   string `json:"bounty_id"`
	FromStatus string `json:"from_status"`
	ToStatus   string `json:"to_status"`
	Reason     string `json:"reason"`
	ActorType  string `json:"actor_type"`
	// TakerID is the taker when the event happened, absent when there was none (CI-B-028 (3)): the new taker on B2,
	// the taker being removed on B8, the bounty's taker otherwise.
	TakerID *string `json:"taker_id,omitempty"`
}

// lockForTransition loads bounty id FOR UPDATE in tx. Unknown or malformed id → 404.
func lockForTransition(ctx context.Context, tx pgx.Tx, id string) (bountydb.Bounty, error) {
	if !ids.ValidULID(id) {
		return bountydb.Bounty{}, yterr.ErrNotFound
	}
	b, err := bountydb.New(tx).LockBounty(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return bountydb.Bounty{}, yterr.ErrNotFound
	}
	if err != nil {
		return bountydb.Bounty{}, fmt.Errorf("lock bounty: %w", err)
	}
	return b, nil
}

// Apply performs trigger t on bounty b in tx: docs/state-machines.md §0 rule 2 in one place, shared by human
// actions and the timeout scans (rule 3). b must have been read in tx with LockBounty, so the row is locked and
// the status check below is final. In order:
//
//  1. look the rule up; a pair not in the table → 409 ILLEGAL_STATE_TRANSITION, nothing written;
//  2. conditional UPDATE on (status, version), version+1, hold_state released/consumed when the rule ends the hold,
//     taker_id set to actorID by B2 (take), cleared by B8 (reopen) and kept otherwise; B7 counts the failed
//     pre-check (pre_check_count + 1); B8 appends the old taker to excluded_taker_ids and resets submission_count and
//     pre_check_count to 0 (CI-A-013 (2));
//  3. bounty_events row (who, when, from, to, reason);
//  4. the rule's ledger postings with their deterministic keys (P-RELEASE skipped when hold_state is 'none');
//  5. bounty.status_changed outbox row.
//
// actorID is nil for system and admin triggers without a user. Everything runs inside a savepoint that is rolled
// back on any error, so an error means nothing was written even if the caller (a batch scan) goes on and commits.
//
// Apply is ApplyWith without effects: it serves the rules that set no timer and no text (B2–B8, B12, B13, B15, B17).
func (s *Service) Apply(ctx context.Context, tx pgx.Tx, b bountydb.Bounty, t Trigger, actorID *string, now time.Time) (bountydb.Bounty, error) {
	return s.ApplyWith(ctx, tx, b, t, actorID, now, Effects{})
}

// ApplyWith is Apply for the rules that also set columns from config_params or from the request: B9 and B9b
// (due_at = now + acceptance timeout), B10 (result_public_at = now + result_public_days), B11 (due_at = now + taker
// response timeout, reject_reason). Such a rule without eff.Timing (or B11 without a reason) is a programming error
// and writes nothing.
func (s *Service) ApplyWith(ctx context.Context, tx pgx.Tx, b bountydb.Bounty, t Trigger, actorID *string, now time.Time, eff Effects) (bountydb.Bounty, error) {
	sp, err := tx.Begin(ctx) // pgx: a nested Begin is a SAVEPOINT
	if err != nil {
		return bountydb.Bounty{}, fmt.Errorf("transition savepoint: %w", err)
	}
	nb, err := s.apply(ctx, sp, b, t, actorID, now, eff)
	if err != nil {
		_ = sp.Rollback(ctx)
		return bountydb.Bounty{}, err
	}
	if err := sp.Commit(ctx); err != nil { // RELEASE SAVEPOINT
		return bountydb.Bounty{}, fmt.Errorf("transition release savepoint: %w", err)
	}
	return nb, nil
}

func (s *Service) apply(ctx context.Context, tx pgx.Tx, b bountydb.Bounty, t Trigger, actorID *string, now time.Time, eff Effects) (bountydb.Bounty, error) {
	from := Status(b.Status)
	rule, ok := Lookup(from, t)
	if !ok {
		return bountydb.Bounty{}, yterr.ErrIllegalState
	}

	postings, holdState, err := postingsFor(b, rule, eff)
	if err != nil {
		return bountydb.Bounty{}, err
	}

	// taker_id: B2 sets it to the actor; B8 (reopen, E61) clears it and appends the old taker to excluded_taker_ids
	// below. Every other rule keeps it. B7 and B8 split the pre-check failures on pre_check_count (failures so far):
	// B7 only while it is below PrecheckReturns, B8 only from there on (docs/state-machines.md §1 guards).
	taker := b.TakerID
	switch t {
	case TrigTake:
		if actorID == nil {
			return bountydb.Bounty{}, fmt.Errorf("transition %s %s: take without a taker", rule.ID, b.ID)
		}
		taker = actorID
	case TrigPrecheckFailed:
		if b.PreCheckCount >= PrecheckReturns {
			return bountydb.Bounty{}, yterr.ErrIllegalState
		}
	case TrigPrecheckFailedFinal:
		// B8b replaces B8 on an AI bounty: a reopen would wait for a taker nobody may be (FR-BT-11).
		if b.PreCheckCount < PrecheckReturns || b.Mode == ModeAI {
			return bountydb.Bounty{}, yterr.ErrIllegalState
		}
		if b.TakerID == nil {
			return bountydb.Bounty{}, fmt.Errorf("transition %s %s: reopen without a taker", rule.ID, b.ID)
		}
		taker = nil
	case TrigAIFailed: // B3b, B8b: mode=ai only; B8b only on the third failure, as B8
		if b.Mode != ModeAI || (from == StatusAIPrecheck && b.PreCheckCount < PrecheckReturns) {
			return bountydb.Bounty{}, yterr.ErrIllegalState
		}
	}

	cols, err := ruleColumns(b, rule, now, eff)
	if err != nil {
		return bountydb.Bounty{}, err
	}

	q := bountydb.New(tx)
	nb, err := q.TransitionBounty(ctx, bountydb.TransitionBountyParams{
		ID: b.ID, FromStatus: string(from), Version: b.Version, ToStatus: string(rule.To), HoldState: holdState,
		TakerID: taker, DueAt: cols.dueAt, RejectReason: cols.rejectReason, ResultPublicAt: cols.resultPublicAt,
		AiPrecheckSkipped: cols.precheckSkipped,
	})
	if errors.Is(err, pgx.ErrNoRows) { // §0 rule 2: the take loser gets BOUNTY_ALREADY_TAKEN
		if t == TrigTake {
			return bountydb.Bounty{}, errAlreadyTaken
		}
		return bountydb.Bounty{}, errVersionConflict
	}
	if err != nil {
		return bountydb.Bounty{}, fmt.Errorf("transition %s %s: %w", rule.ID, b.ID, err)
	}

	// B7: pre_check_count + 1. B8: the old taker is excluded and both counters go back to 0, so the next taker has its
	// own submissions (CI-A-013 (2)).
	if t == TrigPrecheckFailed || t == TrigPrecheckFailedFinal {
		final := t == TrigPrecheckFailedFinal
		old := ""
		if final {
			old = *b.TakerID
		}
		n, err := q.RecordPrecheckFailure(ctx, bountydb.RecordPrecheckFailureParams{ID: b.ID, Reopen: final, OldTaker: old})
		if err != nil {
			return bountydb.Bounty{}, fmt.Errorf("transition %s %s: precheck failure: %w", rule.ID, b.ID, err)
		}
		if n != 1 {
			return bountydb.Bounty{}, fmt.Errorf("transition %s %s: precheck failure: %d rows updated", rule.ID, b.ID, n)
		}
		if final {
			nb.PreCheckCount, nb.SubmissionCount = 0, 0
			nb.ExcludedTakerIds = append(append([]string(nil), nb.ExcludedTakerIds...), old)
		} else {
			nb.PreCheckCount++
		}
	}

	fromStr := string(from)
	if _, err := q.InsertBountyEvent(ctx, bountydb.InsertBountyEventParams{
		ID: ids.NewULID(), BountyID: b.ID, FromStatus: &fromStr, ToStatus: string(rule.To), ActorType: string(rule.Actor),
		ActorID: actorID, Reason: rule.Reason, Note: eff.EventNote, CreatedAt: now,
	}); err != nil {
		return bountydb.Bounty{}, fmt.Errorf("insert bounty event: %w", err)
	}

	// PostAll locks the accounts of all postings (e.g. P-SETTLE + P-RELEASE) in one ascending pass.
	if _, err := s.Poster.PostAll(ctx, tx, postings); err != nil {
		return bountydb.Bounty{}, fmt.Errorf("transition %s %s: %w", rule.ID, b.ID, err)
	}

	eventTaker := taker // B2: the new taker; every rule but B8 keeps it
	if eventTaker == nil {
		eventTaker = b.TakerID // B8: the taker it removes
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventStatusChanged, AggregateType: AggregateType, AggregateID: b.ID,
		PartitionKey: b.ID, Payload: statusChangedPayload{
			BountyID: b.ID, FromStatus: fromStr, ToStatus: string(rule.To), Reason: rule.Reason, ActorType: string(rule.Actor),
			TakerID: eventTaker,
		},
	}); err != nil {
		return bountydb.Bounty{}, fmt.Errorf("outbox %s: %w", EventStatusChanged, err)
	}
	return nb, nil
}

// rulePostings builds the ledger postings of rule for bounty b (docs/state-machines.md §7) and the hold_state after
// the transition. The publish fee is never part of any of them (FR-BT-2): P-REFUND returns the reward only.
func rulePostings(b bountydb.Bounty, rule Rule) ([]ledger.Posting, string, error) {
	return rulePostingsWith(b, rule, nil)
}

// rulePostingsWith is rulePostings with the input of P-COMPENSATE (B14); a rule with P-COMPENSATE and comp nil is a
// programming error and builds nothing.
func rulePostingsWith(b bountydb.Bounty, rule Rule, comp *Compensation) ([]ledger.Posting, string, error) {
	return postingsFor(b, rule, Effects{Compensation: comp})
}

// postingsFor builds the postings of rule with the inputs eff carries: eff.Compensation for P-COMPENSATE (B14),
// eff.Mediation for P-MEDIATE (B16). A rule whose posting lacks its input builds nothing and fails.
func postingsFor(b bountydb.Bounty, rule Rule, eff Effects) ([]ledger.Posting, string, error) {
	comp := eff.Compensation
	hold := b.HoldState
	var out []ledger.Posting
	for _, p := range rule.Postings {
		switch p {
		case PRefund:
			out = append(out, ledger.RefundPosting(b.ID, b.PosterID, b.Reward))
		case PSettle:
			if b.TakerID == nil {
				return nil, "", fmt.Errorf("transition %s %s: settle without a taker", rule.ID, b.ID)
			}
			out = append(out, ledger.SettlePosting(b.ID, b.PosterID, *b.TakerID, b.Reward))
		case PRelease:
			if b.HoldState != HoldHeld {
				continue // mode=ai: nothing was held
			}
			rp, ok := ledger.ReleasePosting(b.ID, b.PosterID, b.CompensationHold)
			if !ok {
				return nil, "", fmt.Errorf("transition %s %s: hold_state held with hold %d", rule.ID, b.ID, b.CompensationHold)
			}
			out = append(out, rp)
			hold = HoldReleased
		case PCompensate:
			cp, err := compensatePosting(b, rule, comp)
			if err != nil {
				return nil, "", err
			}
			out = append(out, cp)
			hold = HoldConsumed
		case PMediate:
			mp, err := mediatePosting(b, rule, eff.Mediation)
			if err != nil {
				return nil, "", err
			}
			out = append(out, mp)
		default:
			return nil, "", fmt.Errorf("transition %s %s: posting %s not implemented", rule.ID, b.ID, p)
		}
	}
	return out, hold, nil
}

// compensatePosting is P-COMPENSATE for B14: the whole hold of a mode=human bounty, split per conventions §3 between
// the taker, the three arbitrators and the platform. Anything that would pay the wrong people or leave part of the
// hold behind is an error and nothing is built: no hold held, no taker, no input, an arbitrator missing, twice, or a
// party.
func compensatePosting(b bountydb.Bounty, rule Rule, comp *Compensation) (ledger.Posting, error) {
	fail := func(format string, a ...any) (ledger.Posting, error) {
		return ledger.Posting{}, fmt.Errorf("transition %s %s: compensate: "+format, append([]any{rule.ID, b.ID}, a...)...)
	}
	if b.HoldState != HoldHeld || b.CompensationHold <= 0 {
		return fail("hold_state %s with hold %d", b.HoldState, b.CompensationHold)
	}
	if b.TakerID == nil {
		return fail("no taker")
	}
	if comp == nil {
		return fail("no compensation input")
	}
	seen := map[string]bool{b.PosterID: true, *b.TakerID: true}
	for _, a := range comp.Arbitrators {
		if !ids.ValidULID(a) || seen[a] {
			return fail("arbitrator %q is missing, repeated or a party", a)
		}
		seen[a] = true
	}
	split, err := ledger.CompensationShares(b.Reward, b.CompensationHold, comp.PctTaker, comp.PctArbitrators)
	if err != nil {
		return fail("%w", err)
	}
	if split.Total() != b.CompensationHold { // CompensationShares guarantees it; the hold must be consumed exactly
		return fail("split %+v does not sum to the hold %d", split, b.CompensationHold)
	}
	return ledger.CompensatePosting(b.ID, b.PosterID, *b.TakerID, comp.Arbitrators, split), nil
}

// mediatePosting is P-MEDIATE for B16: the reward frozen at publish split by the ratio of the accepted round
// (docs/conventions.md §3), the taker's part to the taker and the rest back to the poster. No taker, no input or a
// ratio that is not one of the contract's (70, 60, 50) is an error and nothing is built.
func mediatePosting(b bountydb.Bounty, rule Rule, m *Mediation) (ledger.Posting, error) {
	if b.TakerID == nil {
		return ledger.Posting{}, fmt.Errorf("transition %s %s: mediate: no taker", rule.ID, b.ID)
	}
	if m == nil || !ValidMediationRatio(m.Ratio) {
		return ledger.Posting{}, fmt.Errorf("transition %s %s: mediate: no ratio 70, 60 or 50 (%+v)", rule.ID, b.ID, m)
	}
	split, err := ledger.MediationShares(b.Reward, m.Ratio)
	if err != nil {
		return ledger.Posting{}, fmt.Errorf("transition %s %s: mediate: %w", rule.ID, b.ID, err)
	}
	return ledger.MediatePosting(b.ID, b.PosterID, *b.TakerID, split), nil
}

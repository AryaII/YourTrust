package review

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
)

// TestFR_RV_5_OverturnChanges: the overturn rules of §8. The authors and the agreed reviewers the overturned round
// credited get verdict_overturned_author (−3, ref claim) and verdict_overturned_reviewer (−2, ref the old vote); the
// authors of items with the new verdict's stance created after the overturned verdict was made get
// overturn_evidence_author (+3) once each; an item with the new stance from before that, or the old stance after it,
// gets nothing. Every change carries the new round; the order is deterministic.
func TestFR_RV_5_OverturnChanges(t *testing.T) {
	decided := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prev := PreviousRound{
		Verdict: "supported", Authors: []string{"uB", "uA", "uB"}, DecidedAt: decided,
		Agreed: []PanelVote{{ID: "v2", ReviewerID: "r2", Decision: "supported"}, {ID: "v1", ReviewerID: "r1", Decision: "supported"}},
	}
	ev := []claim.SettlementItem{
		{ID: "e1", AuthorID: "uA", Stance: "support", CreatedAt: decided.Add(-time.Hour)},
		{ID: "e2", AuthorID: "uR", Stance: "refute", CreatedAt: decided.Add(-time.Hour)},  // new stance, before: nothing
		{ID: "e3", AuthorID: "uN", Stance: "refute", CreatedAt: decided.Add(time.Second)}, // overturned it
		{ID: "e4", AuthorID: "uN", Stance: "refute", CreatedAt: decided.Add(time.Hour)},   // same author: once
		{ID: "e5", AuthorID: "uM", Stance: "refute", CreatedAt: decided.Add(2 * time.Hour)},
		{ID: "e6", AuthorID: "uS", Stance: "support", CreatedAt: decided.Add(time.Hour)}, // old stance, after: nothing
		{ID: "e7", AuthorID: "uE", Stance: "refute", CreatedAt: decided},                 // not after: nothing
	}
	got := OverturnChanges(OverturnInput{ClaimID: "c", Domain: "health", Verdict: "refuted", VerdictSeq: 3, Previous: prev, Evidence: ev})
	var flat []change
	for _, c := range got {
		require.NotNil(t, c.VerdictSeq)
		assert.Equal(t, int32(3), *c.VerdictSeq, "keyed by the new round")
		assert.Equal(t, "health", c.Domain)
		flat = append(flat, change{c.UserID, c.Reason, c.RefType, c.RefID})
	}
	assert.Equal(t, []change{
		{"uA", account.ReasonVerdictOverturnedAuthor, RefTypeClaim, "c"},
		{"uB", account.ReasonVerdictOverturnedAuthor, RefTypeClaim, "c"},
		{"r1", account.ReasonVerdictOverturnedReviewer, RefTypeReviewVote, "v1"},
		{"r2", account.ReasonVerdictOverturnedReviewer, RefTypeReviewVote, "v2"},
		{"uM", account.ReasonOverturnEvidenceAuthor, RefTypeClaim, "c"},
		{"uN", account.ReasonOverturnEvidenceAuthor, RefTypeClaim, "c"},
	}, flat)
	assert.Equal(t, got, OverturnChanges(OverturnInput{ClaimID: "c", Domain: "health", Verdict: "refuted", VerdictSeq: 3, Previous: prev, Evidence: ev}),
		"deterministic")
}

// TestFR_RV_5_SettleChanges_HeldCreditNotPaidAgain: in a round that confirms the verdict, an author who still holds
// evidence_supported_verdict from an earlier round is not paid again (CI-B-021 (7)); a new author is.
func TestFR_RV_5_SettleChanges_HeldCreditNotPaidAgain(t *testing.T) {
	ev := []claim.SettlementItem{{ID: "e1", AuthorID: "uA", Stance: "support"}, {ID: "e2", AuthorID: "uB", Stance: "support"}}
	got := changesOf(t, SettleInput{ClaimID: "c", Domain: "health", Verdict: "supported", VerdictSeq: 1, Evidence: ev, Held: []string{"uA"}})
	assert.Equal(t, []change{{"uB", account.ReasonEvidenceSupportedVerdict, RefTypeClaim, "c"}}, got)
}

// TestFR_RV_5_ByUser: the recompute's batches are one per user, users ascending, each batch in the order given (the
// floor at 0 makes the order inside a user matter).
func TestFR_RV_5_ByUser(t *testing.T) {
	seq := int32(1)
	ch := func(u, reason string) account.ReputationChange {
		return account.ReputationChange{UserID: u, Domain: "health", Reason: reason, RefType: RefTypeClaim, RefID: "c", VerdictSeq: &seq}
	}
	in := []account.ReputationChange{
		ch("u2", account.ReasonEvidenceSupportedVerdict), ch("u1", account.ReasonReviewAgreed),
		ch("u2", account.ReasonVerdictOverturnedAuthor), ch("u3", account.ReasonOverturnEvidenceAuthor),
		ch("u1", account.ReasonVerdictOverturnedReviewer),
	}
	assert.Equal(t, [][]account.ReputationChange{
		{in[1], in[4]}, {in[0], in[2]}, {in[3]},
	}, byUser(in))
	assert.Empty(t, byUser(nil))
}

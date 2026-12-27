package review

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// change is the part of a ReputationChange the rules decide.
type change struct{ user, reason, refType, ref string }

func changesOf(t *testing.T, in SettleInput) []change {
	t.Helper()
	var out []change
	for _, c := range SettleChanges(in) {
		require.NotNil(t, c.VerdictSeq)
		assert.Equal(t, in.VerdictSeq, *c.VerdictSeq, "every change names the round")
		assert.Equal(t, in.Domain, c.Domain)
		out = append(out, change{c.UserID, c.Reason, c.RefType, c.RefID})
	}
	return out
}

// TestFR_RV_4_SettleChanges: the §8 rules at C4. Authors whose stance supports the verdict get evidence_supported_verdict
// once per claim however many items; the other stance gets nothing; reviewers agree or differ by their vote
// (insufficient differs); the order is deterministic.
func TestFR_RV_4_SettleChanges(t *testing.T) {
	ev := []claim.SettlementItem{
		{ID: "e1", AuthorID: "uB", Stance: "support"}, {ID: "e2", AuthorID: "uA", Stance: "refute"},
		{ID: "e3", AuthorID: "uB", Stance: "support"}, {ID: "e4", AuthorID: "uC", Stance: "support"},
	}
	votes := []PanelVote{{ID: "v3", ReviewerID: "r3", Decision: "insufficient"}, {ID: "v1", ReviewerID: "r1", Decision: "supported"},
		{ID: "v2", ReviewerID: "r2", Decision: "refuted"}}
	got := changesOf(t, SettleInput{ClaimID: "c", Domain: "health", Verdict: "supported", VerdictSeq: 2, Evidence: ev, Votes: votes})
	assert.Equal(t, []change{
		{"uB", account.ReasonEvidenceSupportedVerdict, RefTypeClaim, "c"},
		{"uC", account.ReasonEvidenceSupportedVerdict, RefTypeClaim, "c"},
		{"r1", account.ReasonReviewAgreed, RefTypeReviewVote, "v1"},
		{"r2", account.ReasonReviewDisagreed, RefTypeReviewVote, "v2"},
		{"r3", account.ReasonReviewDisagreed, RefTypeReviewVote, "v3"},
	}, got)

	got = changesOf(t, SettleInput{ClaimID: "c", Domain: "finance", Verdict: "refuted", Evidence: ev, Votes: votes})
	assert.Equal(t, []change{
		{"uA", account.ReasonEvidenceSupportedVerdict, RefTypeClaim, "c"},
		{"r1", account.ReasonReviewDisagreed, RefTypeReviewVote, "v1"},
		{"r2", account.ReasonReviewAgreed, RefTypeReviewVote, "v2"},
		{"r3", account.ReasonReviewDisagreed, RefTypeReviewVote, "v3"},
	}, got, "the mirror verdict")

	assert.Empty(t, SettleChanges(SettleInput{ClaimID: "c", Domain: "health", Verdict: "supported"}), "nothing to judge")
}

// TestFR_RV_4_SettlerRefusesMalformedEvents: a malformed request is permanent (dead-lettered) before any database work;
// the other events of claim.events are skipped.
func TestFR_RV_4_SettlerRefusesMalformedEvents(t *testing.T) {
	h := &Settler{} // no service: none of these may reach it
	rec := func(eventType, eventID, payload string) kafka.Record {
		return kafka.Record{Topic: "claim.events", Value: []byte(fmt.Sprintf(
			`{"event_id":%q,"event_type":%q,"payload":%s}`, eventID, eventType, payload))}
	}
	const okID = "0b8a4f3e-2d0c-4a59-9b56-6a0e7d1f0c11"
	const claimID = "01JFA0000000000000000000AA"
	assert.NoError(t, h.Handle(context.Background(), rec("vote.cast", okID, `{}`)), "other event types are skipped")
	for name, r := range map[string]kafka.Record{
		"not JSON":                 {Value: []byte("{")},
		"bad event id":             rec("reputation.settlement_requested", "x", `{"claim_id":"`+claimID+`","verdict_seq":0,"kind":"settle"}`),
		"bad claim id":             rec("reputation.settlement_requested", okID, `{"claim_id":"c1","verdict_seq":0,"kind":"settle"}`),
		"no seq":                   rec("reputation.settlement_requested", okID, `{"claim_id":"`+claimID+`","kind":"settle"}`),
		"negative seq":             rec("reputation.settlement_requested", okID, `{"claim_id":"`+claimID+`","verdict_seq":-1,"kind":"settle"}`),
		"huge seq":                 rec("reputation.settlement_requested", okID, `{"claim_id":"`+claimID+`","verdict_seq":4294967296,"kind":"settle"}`),
		"recompute before FR-RV-5": rec("reputation.settlement_requested", okID, `{"claim_id":"`+claimID+`","verdict_seq":1,"kind":"recompute"}`),
		"unknown kind":             rec("reputation.settlement_requested", okID, `{"claim_id":"`+claimID+`","verdict_seq":0,"kind":"refund"}`),
	} {
		t.Run(name, func(t *testing.T) {
			err := h.Handle(context.Background(), r)
			require.Error(t, err)
			assert.True(t, kafka.IsPermanent(err), "%v", err)
		})
	}
}

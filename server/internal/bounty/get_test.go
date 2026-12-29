package bounty

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestFR_BT_3_GetBountyViewerActions: allowed_actions of getBounty are the state table's actions for the role, minus
// what the action endpoint would refuse right now (deadline, due_at, submission limit, excluded taker, AI-only
// bounty), minus the actions whose endpoints are not built yet (request_arbitration M7, rate M5).
func TestFR_BT_3_GetBountyViewerActions(t *testing.T) {
	type A = oapi.BountyDetailAllowedActions
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cfg := SubmitConfig{maxSubmissions: 3}
	poster, taker, other := oapi.BountyDetailMyRolePoster, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailMyRoleOther
	const caller = "01J0000000000000000000000C"
	due := now.Add(time.Hour)
	past := now.Add(-time.Second)
	mk := func(s Status, mut func(b *bountydb.Bounty)) bountydb.Bounty {
		b := bountydb.Bounty{Status: string(s), Mode: ModeHuman, Deadline: now.Add(time.Hour), ExcludedTakerIds: []string{}}
		if mut != nil {
			mut(&b)
		}
		return b
	}
	cases := []struct {
		name string
		b    bountydb.Bounty
		role oapi.BountyDetailMyRole
		want []A
	}{
		{"open, other", mk(StatusOpen, nil), other, []A{oapi.BountyDetailAllowedActionsTake}},
		{"open, other, deadline now", mk(StatusOpen, func(b *bountydb.Bounty) { b.Deadline = now }), other, []A{}},
		{"open, excluded taker", mk(StatusOpen, func(b *bountydb.Bounty) { b.ExcludedTakerIds = []string{caller} }), other, []A{}},
		{"open, AI-only bounty", mk(StatusOpen, func(b *bountydb.Bounty) { b.Mode = ModeAI }), other, []A{}},
		{"open, poster", mk(StatusOpen, nil), poster, []A{oapi.BountyDetailAllowedActionsCancel}},
		{"open, poster after deadline (CI-045)", mk(StatusOpen, func(b *bountydb.Bounty) { b.Deadline = past }), poster,
			[]A{oapi.BountyDetailAllowedActionsCancel}},
		{"in_progress, taker", mk(StatusInProgress, nil), taker, []A{oapi.BountyDetailAllowedActionsSubmit}},
		{"in_progress, taker at the deadline (inclusive)", mk(StatusInProgress, func(b *bountydb.Bounty) { b.Deadline = now }), taker,
			[]A{oapi.BountyDetailAllowedActionsSubmit}},
		{"in_progress, taker after deadline", mk(StatusInProgress, func(b *bountydb.Bounty) { b.Deadline = past }), taker, []A{}},
		{"in_progress, taker at the limit", mk(StatusInProgress, func(b *bountydb.Bounty) { b.SubmissionCount = 3 }), taker, []A{}},
		{"in_progress, other", mk(StatusInProgress, nil), other, []A{}},
		{"pending_acceptance, poster", mk(StatusPendingAcceptance, func(b *bountydb.Bounty) { b.DueAt = &due }), poster,
			[]A{oapi.BountyDetailAllowedActionsAccept, oapi.BountyDetailAllowedActionsReject}},
		{"pending_acceptance, poster after due_at", mk(StatusPendingAcceptance, func(b *bountydb.Bounty) { b.DueAt = &past }), poster,
			[]A{oapi.BountyDetailAllowedActionsAccept}},
		{"pending_acceptance, taker", mk(StatusPendingAcceptance, func(b *bountydb.Bounty) { b.DueAt = &due }), taker, []A{}},
		{"rejected, taker (arbitration since FR-AR-1)", mk(StatusRejected, func(b *bountydb.Bounty) { b.DueAt = &due }), taker,
			[]A{oapi.BountyDetailAllowedActionsAcceptResult, oapi.BountyDetailAllowedActionsRequestArbitration}},
		{"rejected, taker after due_at (B12 until the scan runs; B13 no more, CI-A-022 (3))", mk(StatusRejected,
			func(b *bountydb.Bounty) { b.DueAt = &past }), taker, []A{oapi.BountyDetailAllowedActionsAcceptResult}},
		{"rejected, taker at due_at (the scan matches due_at <= now)", mk(StatusRejected,
			func(b *bountydb.Bounty) { b.DueAt = &now }), taker, []A{oapi.BountyDetailAllowedActionsAcceptResult}},
		{"rejected, taker of an AI-only bounty (no arbitration, CI-024)", mk(StatusRejected, func(b *bountydb.Bounty) {
			b.DueAt, b.Mode = &due, ModeAI
		}), taker, []A{oapi.BountyDetailAllowedActionsAcceptResult}},
		{"arbitrating, taker", mk(StatusArbitrating, nil), taker, []A{}},
		{"arbitrating, poster", mk(StatusArbitrating, nil), poster, []A{}},
		{"rejected, poster", mk(StatusRejected, func(b *bountydb.Bounty) { b.DueAt = &due }), poster, []A{}},
		{"completed, poster (no rating before M5)", mk(StatusCompleted, nil), poster, []A{}},
		{"ai_precheck, taker", mk(StatusAIPrecheck, nil), taker, []A{}},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, viewerActions(c.b, c.role, caller, cfg, now), c.name)
	}
}

// TestFR_BT_9_ResultPublicRule: public from result_public_at on (inclusive); without it, from the completion event +
// result_public_days; never for a bounty that is not completed. The accepted submission is the taker's pass or
// skipped one, never a returned one or another taker's.
func TestFR_BT_9_ResultPublicRule(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	after := 30 * 24 * time.Hour
	at := now
	done := now.Add(-after)
	justNow := now.Add(-after + time.Second)
	completed := bountydb.Bounty{Status: string(StatusCompleted)}
	withAt := completed
	withAt.ResultPublicAt = &at
	future := now.Add(time.Second)
	withFuture := completed
	withFuture.ResultPublicAt = &future
	assert.True(t, resultPublic(withAt, nil, after, now), "at result_public_at")
	assert.False(t, resultPublic(withFuture, &done, after, now), "the column wins over the event")
	assert.True(t, resultPublic(completed, &done, after, now), "no column: completion + 30 d")
	assert.False(t, resultPublic(completed, &justNow, after, now))
	assert.False(t, resultPublic(completed, nil, after, now))
	refunded := bountydb.Bounty{Status: string(StatusRefunded), ResultPublicAt: &at}
	assert.False(t, resultPublic(refunded, &done, after, now))

	taker, old := "01J00000000000000000000TAK", "01J00000000000000000000OLD"
	subs := []bountydb.BountySubmission{
		{ID: "a", TakerID: old, PrecheckStatus: "pass"},
		{ID: "b", TakerID: taker, PrecheckStatus: "fail"},
		{ID: "c", TakerID: taker, PrecheckStatus: "skipped"},
	}
	b := bountydb.Bounty{TakerID: &taker}
	got, ok := acceptedSubmission(b, subs)
	assert.True(t, ok)
	assert.Equal(t, "c", got.ID)
	_, ok = acceptedSubmission(b, subs[:2])
	assert.False(t, ok, "only a returned submission: nothing accepted")
	_, ok = acceptedSubmission(bountydb.Bounty{}, subs)
	assert.False(t, ok, "no taker")
}

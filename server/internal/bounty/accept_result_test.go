package bounty

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// B12 has two triggers (the taker's accept-result and the 48 h no-reply scan) and both only leave rejected: refunded,
// P-REFUND + P-RELEASE, the reason and actor of docs/state-machines.md §1. Every other state refuses both.
func TestFR_BT_7_Rules(t *testing.T) {
	for _, c := range []struct {
		trig   Trigger
		reason string
		actor  Actor
	}{
		{TrigAcceptResult, "result_accepted", ActorUser},
		{TrigAutoAcceptResult, "auto_result_accepted", ActorSystem},
	} {
		r, ok := Lookup(StatusRejected, c.trig)
		require.True(t, ok, c.trig)
		assert.Equal(t, "B12", r.ID)
		assert.Equal(t, StatusRefunded, r.To)
		assert.Equal(t, c.reason, r.Reason)
		assert.Equal(t, c.actor, r.Actor)
		assert.Equal(t, []Posting{PRefund, PRelease}, r.Postings)
		for _, s := range append([]Status{StatusNone}, AllStatuses...) {
			if s == StatusRejected {
				continue
			}
			_, ok := Lookup(s, c.trig)
			assert.False(t, ok, "%s from %s", c.trig, s)
		}
	}
}

// B12 postings: the reward goes back to the poster and the hold is released; the 1-point fee is in neither (FR-BT-2),
// nothing goes to the taker. mode=ai has no hold, so P-RELEASE is skipped and hold_state stays none.
func TestFR_BT_7_RulePostings(t *testing.T) {
	r, _ := Lookup(StatusRejected, TrigAcceptResult)
	poster, taker := ids.NewULID(), ids.NewULID()
	b := bountydb.Bounty{ID: ids.NewULID(), PosterID: poster, TakerID: &taker, Status: string(StatusRejected),
		Mode: ModeHuman, Reward: 150, CompensationHold: 30, HoldState: HoldHeld}

	ps, hold, err := rulePostings(b, r)
	require.NoError(t, err)
	assert.Equal(t, HoldReleased, hold)
	require.Len(t, ps, 2)
	assert.Equal(t, "bounty:"+b.ID+":refund", ps[0].Key)
	assert.Equal(t, []ledger.Leg{{From: ledger.UserFrozen(poster), To: ledger.UserAvailable(poster), Amount: 150}}, ps[0].Legs)
	assert.Equal(t, "bounty:"+b.ID+":hold_release", ps[1].Key)
	assert.Equal(t, []ledger.Leg{{From: ledger.UserFrozen(poster), To: ledger.UserAvailable(poster), Amount: 30}}, ps[1].Legs)

	b.Mode, b.CompensationHold, b.HoldState = ModeAI, 0, HoldNone
	ps, hold, err = rulePostings(b, r)
	require.NoError(t, err)
	assert.Equal(t, HoldNone, hold)
	require.Len(t, ps, 1)
	assert.Equal(t, "bounty:"+b.ID+":refund", ps[0].Key)
}

package bounty

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// B2 is the rule that sets taker_id, from the actor. A take without an actor is a programming error and is refused
// before anything touches the transaction (tx is nil here).
func TestFR_BT_3_ApplyTakeNeedsTaker(t *testing.T) {
	s := &Service{}
	b := bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), Status: string(StatusOpen), Mode: ModeHuman,
		Reward: 10, CompensationHold: 2, HoldState: HoldHeld, Version: 1}
	_, err := s.apply(context.Background(), nil, b, TrigTake, nil, time.Now(), Effects{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "take without a taker")
}

// B7 and B8 split on pre_check_count (docs/state-machines.md §1): B7 only below 2 earlier failures, B8 only from 2 on,
// and B8 needs a taker to exclude. A refused pair is 409 ILLEGAL_STATE_TRANSITION before anything touches the
// transaction (tx is nil).
func TestFR_BT_5_PrecheckFailureGuards(t *testing.T) {
	s := &Service{}
	taker := ids.NewULID()
	mk := func(count int16, taker *string) bountydb.Bounty {
		return bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), TakerID: taker, Status: string(StatusAIPrecheck),
			Mode: ModeHuman, Reward: 10, CompensationHold: 2, HoldState: HoldHeld, Version: 3, PreCheckCount: count}
	}
	for _, c := range []struct {
		trig  Trigger
		count int16
	}{{TrigPrecheckFailed, 2}, {TrigPrecheckFailed, 3}, {TrigPrecheckFailedFinal, 0}, {TrigPrecheckFailedFinal, 1}} {
		_, err := s.apply(context.Background(), nil, mk(c.count, &taker), c.trig, nil, time.Now(), Effects{})
		require.ErrorIs(t, err, yterr.ErrIllegalState, "%s with pre_check_count %d", c.trig, c.count)
	}
	_, err := s.apply(context.Background(), nil, mk(2, nil), TrigPrecheckFailedFinal, nil, time.Now(), Effects{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reopen without a taker")
}

// B2 posts nothing and is a user action from open only (docs/state-machines.md B2).
func TestFR_BT_3_TakeRule(t *testing.T) {
	r, ok := Lookup(StatusOpen, TrigTake)
	require.True(t, ok)
	assert.Equal(t, StatusInProgress, r.To)
	assert.Equal(t, ActorUser, r.Actor)
	assert.Equal(t, "taken", r.Reason)
	assert.Empty(t, r.Postings)
	for _, st := range AllStatuses {
		if st == StatusOpen {
			continue
		}
		_, ok := Lookup(st, TrigTake)
		assert.False(t, ok, "take from %s", st)
	}
}

package bounty

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// B2 is the rule that sets taker_id, from the actor. A take without an actor is a programming error and is refused
// before anything touches the transaction (tx is nil here).
func TestFR_BT_3_ApplyTakeNeedsTaker(t *testing.T) {
	s := &Service{}
	b := bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), Status: string(StatusOpen), Mode: ModeHuman,
		Reward: 10, CompensationHold: 2, HoldState: HoldHeld, Version: 1}
	_, err := s.apply(context.Background(), nil, b, TrigTake, nil, time.Now())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "take without a taker")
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

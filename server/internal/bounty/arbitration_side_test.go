package bounty

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// FR-AR-2, FR-AR-5: CloseArbitration applies B15 (outcome poster) and B14 (outcome taker). B16 (mediated, FR-AR-3) and
// an unknown outcome answer ErrOutcomeNotBuilt, and outcome taker without its compensation input is an error, all
// before any query (the transaction is nil here, so a query would panic). B14 and B15 run end to end in cmd/api
// (TestFR_AR_5_*_Integration, TestFR_AR_2_VotePosterWins_Integration).
func TestFR_AR_2_CloseArbitrationOutcomes(t *testing.T) {
	side := ArbitrationSide{}
	for _, o := range []string{ArbitrationOutcomeMediated, "", "upheld"} {
		_, err := side.CloseArbitration(context.Background(), nil, "01J0000000000000000000000C", ArbitrationClose{Outcome: o}, time.Now())
		require.ErrorIs(t, err, ErrOutcomeNotBuilt, o)
	}
	_, err := side.CloseArbitration(context.Background(), nil, "01J0000000000000000000000C", ArbitrationClose{Outcome: ArbitrationOutcomeTaker}, time.Now())
	require.Error(t, err)

	r, ok := Lookup(StatusArbitrating, TrigArbitratedPoster)
	require.True(t, ok)
	assert.Equal(t, "B15", r.ID)
	assert.Equal(t, StatusRefunded, r.To)
	assert.Equal(t, []Posting{PRefund, PRelease}, r.Postings)
}

// FR-AR-5: B14's postings are P-SETTLE of the reward and P-COMPENSATE of the whole hold, and the hold ends consumed.
// Reward 200, hold 40: taker 200 + 20, each arbitrator 6, platform 2.
func TestFR_AR_5_B14Postings(t *testing.T) {
	r, ok := Lookup(StatusArbitrating, TrigArbitratedTaker)
	require.True(t, ok)
	require.Equal(t, "B14", r.ID)
	require.Equal(t, StatusCompleted, r.To)

	poster, taker := ids.NewULID(), ids.NewULID()
	arbs := [3]string{ids.NewULID(), ids.NewULID(), ids.NewULID()}
	b := bountydb.Bounty{ID: ids.NewULID(), PosterID: poster, TakerID: &taker, Reward: 200, CompensationHold: 40, HoldState: HoldHeld}
	ps, hold, err := rulePostingsWith(b, r, &Compensation{Arbitrators: arbs, PctTaker: 10, PctArbitrators: 9})
	require.NoError(t, err)
	require.Equal(t, HoldConsumed, hold)
	require.Len(t, ps, 2)
	require.Equal(t, "bounty:"+b.ID+":settle", ps[0].Key)
	require.Equal(t, "bounty:"+b.ID+":compensate", ps[1].Key)
	net := map[ledger.Account]int64{}
	for _, p := range ps {
		n, _ := p.Deltas()
		for a, d := range n {
			net[a] += d
		}
	}
	assert.EqualValues(t, -240, net[ledger.UserFrozen(poster)], "reward + the whole hold leave the poster's frozen account")
	assert.EqualValues(t, 220, net[ledger.UserAvailable(taker)])
	for _, a := range arbs {
		assert.EqualValues(t, 6, net[ledger.UserAvailable(a)])
	}
	assert.EqualValues(t, 2, net[ledger.PlatformIncome()])
}

// FR-AR-5: P-COMPENSATE is never built when it would pay the wrong people or nothing was held: no input, a party or a
// repeated arbitrator among the three, a missing arbitrator, no taker, or no hold (mode=ai).
func TestFR_AR_5_B14RefusesBadInput(t *testing.T) {
	r, _ := Lookup(StatusArbitrating, TrigArbitratedTaker)
	poster, taker := ids.NewULID(), ids.NewULID()
	a1, a2, a3 := ids.NewULID(), ids.NewULID(), ids.NewULID()
	good := bountydb.Bounty{ID: ids.NewULID(), PosterID: poster, TakerID: &taker, Reward: 200, CompensationHold: 40, HoldState: HoldHeld}
	comp := func(a [3]string) *Compensation { return &Compensation{Arbitrators: a, PctTaker: 10, PctArbitrators: 9} }

	noTaker := good
	noTaker.TakerID = nil
	noHold := good
	noHold.CompensationHold, noHold.HoldState = 0, HoldNone
	released := good
	released.HoldState = HoldReleased
	for name, c := range map[string]struct {
		b    bountydb.Bounty
		comp *Compensation
	}{
		"no input":            {good, nil},
		"poster arbitrates":   {good, comp([3]string{a1, a2, poster})},
		"taker arbitrates":    {good, comp([3]string{taker, a2, a3})},
		"repeated arbitrator": {good, comp([3]string{a1, a1, a3})},
		"missing arbitrator":  {good, comp([3]string{a1, a2, ""})},
		"no taker":            {noTaker, comp([3]string{a1, a2, a3})},
		"no hold":             {noHold, comp([3]string{a1, a2, a3})},
		"hold released":       {released, comp([3]string{a1, a2, a3})},
		"bad percentage":      {good, &Compensation{Arbitrators: [3]string{a1, a2, a3}, PctTaker: 101, PctArbitrators: 9}},
	} {
		_, _, err := rulePostingsWith(c.b, r, c.comp)
		require.Error(t, err, name)
	}
}

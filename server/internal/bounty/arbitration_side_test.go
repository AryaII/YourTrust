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

// FR-AR-2, FR-AR-3, FR-AR-5: CloseArbitration applies B15 (outcome poster), B14 (outcome taker) and B16 (mediated). An
// unknown outcome answers ErrUnknownOutcome; outcome taker without its compensation input and outcome mediated without
// a ratio of 70, 60 or 50 are errors, all before any query (the transaction is nil here, so a query would panic). B14,
// B15 and B16 run end to end in cmd/api (TestFR_AR_5_*_Integration, TestFR_AR_2_VotePosterWins_Integration,
// TestFR_AR_3_*_Integration).
func TestFR_AR_2_CloseArbitrationOutcomes(t *testing.T) {
	side := ArbitrationSide{}
	const id = "01J0000000000000000000000C"
	for _, o := range []string{"", "upheld", "dismissed"} {
		_, err := side.CloseArbitration(context.Background(), nil, id, ArbitrationClose{Outcome: o}, time.Now())
		require.ErrorIs(t, err, ErrUnknownOutcome, o)
	}
	_, err := side.CloseArbitration(context.Background(), nil, id, ArbitrationClose{Outcome: ArbitrationOutcomeTaker}, time.Now())
	require.Error(t, err)
	for _, m := range []*Mediation{nil, {Ratio: 0}, {Ratio: 65}, {Ratio: 100}} {
		_, err := side.CloseArbitration(context.Background(), nil, id, ArbitrationClose{Outcome: ArbitrationOutcomeMediated, Mediation: m}, time.Now())
		require.Error(t, err, "%+v", m)
	}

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

// FR-AR-3: B16's postings are P-MEDIATE of the reward by the round's ratio and P-RELEASE of the whole hold; the hold
// ends released. Reward 15, hold 3, ratio 70: taker 10, the poster gets 5 of the reward back and the hold of 3. For
// every case the poster's frozen account loses exactly reward + hold, and nothing reaches platform_income.
func TestFR_AR_3_B16Postings(t *testing.T) {
	r, ok := Lookup(StatusArbitrating, TrigMediated)
	require.True(t, ok)
	require.Equal(t, "B16", r.ID)
	require.Equal(t, StatusCompleted, r.To)
	require.Equal(t, "mediated", r.Reason)

	poster, taker := ids.NewULID(), ids.NewULID()
	for _, c := range []struct{ reward, ratio, toTaker int64 }{
		{15, 70, 10}, {15, 60, 9}, {15, 50, 7}, {10000, 70, 7000}, {10, 50, 5},
	} {
		hold := ledger.CompensationHold(c.reward, 20)
		b := bountydb.Bounty{ID: ids.NewULID(), PosterID: poster, TakerID: &taker, Reward: c.reward, CompensationHold: hold, HoldState: HoldHeld}
		ps, hs, err := postingsFor(b, r, Effects{Mediation: &Mediation{Ratio: c.ratio}})
		require.NoError(t, err)
		require.Equal(t, HoldReleased, hs)
		require.Len(t, ps, 2)
		require.Equal(t, "bounty:"+b.ID+":mediate", ps[0].Key)
		require.Equal(t, "bounty:"+b.ID+":hold_release", ps[1].Key)
		net := map[ledger.Account]int64{}
		for _, p := range ps {
			n, _ := p.Deltas()
			for a, d := range n {
				net[a] += d
			}
		}
		assert.EqualValues(t, 0, net[ledger.PlatformIncome()], "mediation is not consumption")
		assert.EqualValues(t, -(c.reward + hold), net[ledger.UserFrozen(poster)], "%+v", c)
		assert.EqualValues(t, c.toTaker, net[ledger.UserAvailable(taker)], "%+v", c)
		assert.EqualValues(t, c.reward-c.toTaker+hold, net[ledger.UserAvailable(poster)], "%+v", c)
	}
}

// FR-AR-3: P-MEDIATE is never built without a taker or without a ratio of the contract (70, 60, 50).
func TestFR_AR_3_B16RefusesBadInput(t *testing.T) {
	r, _ := Lookup(StatusArbitrating, TrigMediated)
	poster, taker := ids.NewULID(), ids.NewULID()
	good := bountydb.Bounty{ID: ids.NewULID(), PosterID: poster, TakerID: &taker, Reward: 200, CompensationHold: 40, HoldState: HoldHeld}
	noTaker := good
	noTaker.TakerID = nil
	for name, c := range map[string]struct {
		b bountydb.Bounty
		m *Mediation
	}{
		"no input": {good, nil}, "ratio 0": {good, &Mediation{}}, "ratio 65": {good, &Mediation{Ratio: 65}},
		"ratio 100": {good, &Mediation{Ratio: 100}}, "no taker": {noTaker, &Mediation{Ratio: 70}},
	} {
		_, _, err := postingsFor(c.b, r, Effects{Mediation: c.m})
		require.Error(t, err, name)
	}
}

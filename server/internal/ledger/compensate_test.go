package ledger

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// FR-AR-5, E9: the worked examples of docs/conventions.md §3 with the default percentages (10 taker, 9 shared by the
// three arbitrators): F=200 → hold 40 = 20 + 3×6 + 2; F=150 → hold 30 = 15 + 3×4 + 3.
func TestFR_AR_5_E9_WorkedExamples(t *testing.T) {
	for _, c := range []struct {
		reward int64
		want   CompensationSplit
	}{
		{200, CompensationSplit{Taker: 20, Each: 6, Platform: 2}},
		{150, CompensationSplit{Taker: 15, Each: 4, Platform: 3}},
		{10, CompensationSplit{Taker: 1, Each: 0, Platform: 1}}, // the smallest reward: the arbitrators get 0 each
		{10000, CompensationSplit{Taker: 1000, Each: 300, Platform: 100}},
	} {
		got, err := CompensationShares(c.reward, CompensationHold(c.reward, 20), 10, 9)
		require.NoError(t, err)
		require.Equal(t, c.want, got, "reward %d", c.reward)
		require.Equal(t, CompensationHold(c.reward, 20), got.Total())
	}
}

// FR-AR-5: property test. For any reward 10..10000, any hold frozen at publish (any percentage sum 0..100) and any
// percentages in force at payout (they may have changed since), the parts are never negative, never above their
// percentage, and sum to the hold exactly: the hold is consumed to the point, never overdrawn, never left over.
func TestFR_AR_5_SharesSumToTheHold(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 200000; i++ {
		reward := 10 + rng.Int63n(9991)
		hold := CompensationHold(reward, rng.Int63n(101))
		pt, pa := rng.Int63n(101), rng.Int63n(101)
		s, err := CompensationShares(reward, hold, pt, pa)
		require.NoError(t, err)
		require.Equal(t, hold, s.Total(), "reward %d hold %d pct %d/%d", reward, hold, pt, pa)
		require.GreaterOrEqual(t, s.Taker, int64(0))
		require.GreaterOrEqual(t, s.Each, int64(0))
		require.GreaterOrEqual(t, s.Platform, int64(0))
		require.LessOrEqual(t, s.Taker, reward*pt/100, "the taker never gets more than its percentage")
		require.LessOrEqual(t, s.Each, reward*pa/300, "an arbitrator never gets more than its percentage")
	}
}

func TestFR_AR_5_SharesRefuseBadInput(t *testing.T) {
	for _, c := range [][4]int64{{0, 0, 10, 9}, {100, -1, 10, 9}, {100, 20, -1, 9}, {100, 20, 10, 101}, {100, 20, 101, 0}} {
		_, err := CompensationShares(c[0], c[1], c[2], c[3])
		require.ErrorIs(t, err, ErrCompensationInput, "%v", c)
	}
}

// FR-AR-5: P-COMPENSATE takes the whole hold out of the poster's frozen account, one leg per receiver, legs of 0 left
// out; only the platform part is consumption (docs/state-machines.md §7).
func TestFR_AR_5_CompensatePostingShape(t *testing.T) {
	b, poster, taker := ids.NewULID(), ids.NewULID(), ids.NewULID()
	arbs := [3]string{ids.NewULID(), ids.NewULID(), ids.NewULID()}

	p := CompensatePosting(b, poster, taker, arbs, CompensationSplit{Taker: 20, Each: 6, Platform: 2})
	requireBalanced(t, p)
	require.Equal(t, "bounty:"+b+":compensate", p.Key)
	require.Len(t, p.Legs, 5)
	net, _ := p.Deltas()
	require.EqualValues(t, -40, net[UserFrozen(poster)])
	require.EqualValues(t, 20, net[UserAvailable(taker)])
	for _, a := range arbs {
		require.EqualValues(t, 6, net[UserAvailable(a)])
	}
	require.EqualValues(t, 2, net[PlatformIncome()])
	require.EqualValues(t, 2, Consumption(p))

	small := CompensatePosting(b, poster, taker, arbs, CompensationSplit{Taker: 1, Each: 0, Platform: 1}) // F = 10
	requireBalanced(t, small)
	require.Len(t, small.Legs, 2, "no leg of 0 points")
}

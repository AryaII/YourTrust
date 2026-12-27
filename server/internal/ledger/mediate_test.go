package ledger

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// FR-AR-3: the mediated split of docs/conventions.md §3 for the three ratios (70, 60, 50 % to the taker), floor to the
// taker, the rest back to the poster.
func TestFR_AR_3_MediationWorkedExamples(t *testing.T) {
	for _, c := range []struct {
		reward, ratio int64
		want          MediationSplit
	}{
		{100, 70, MediationSplit{Taker: 70, Poster: 30}},
		{15, 70, MediationSplit{Taker: 10, Poster: 5}}, // 10.5 floors to 10
		{15, 60, MediationSplit{Taker: 9, Poster: 6}},
		{15, 50, MediationSplit{Taker: 7, Poster: 8}}, // 7.5 floors to 7: the poster keeps the remainder
		{10, 50, MediationSplit{Taker: 5, Poster: 5}},
		{10000, 70, MediationSplit{Taker: 7000, Poster: 3000}},
	} {
		got, err := MediationShares(c.reward, c.ratio)
		require.NoError(t, err)
		require.Equal(t, c.want, got, "reward %d ratio %d", c.reward, c.ratio)
	}
}

// FR-AR-3: property test (brief, M7 row 5). For any reward 10..10000 and any round (ratio 70, 60, 50), and for any
// ratio 0..100 as well, taker part + poster part = the frozen reward exactly, neither is negative and the taker never
// gets more than its ratio.
func TestFR_AR_3_MediationSumsToTheReward(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 200000; i++ {
		reward := 10 + rng.Int63n(9991)
		ratio := []int64{70, 60, 50}[i%3]
		if i%2 == 1 {
			ratio = rng.Int63n(101)
		}
		s, err := MediationShares(reward, ratio)
		require.NoError(t, err)
		require.Equal(t, reward, s.Taker+s.Poster, "reward %d ratio %d", reward, ratio)
		require.GreaterOrEqual(t, s.Taker, int64(0))
		require.GreaterOrEqual(t, s.Poster, int64(0))
		require.LessOrEqual(t, s.Taker*100, reward*ratio, "the taker never gets more than its ratio")
	}
}

func TestFR_AR_3_MediationRefusesBadInput(t *testing.T) {
	for _, c := range [][2]int64{{0, 70}, {-5, 70}, {100, -1}, {100, 101}} {
		_, err := MediationShares(c[0], c[1])
		require.ErrorIs(t, err, ErrMediationInput, "%v", c)
	}
}

// FR-AR-3: P-MEDIATE takes the whole reward out of the poster's frozen account, part to the taker and the rest back
// to the poster; nothing is consumption (docs/state-machines.md §7: P-MEDIATE moves points between users).
func TestFR_AR_3_MediatePostingShape(t *testing.T) {
	b, poster, taker := ids.NewULID(), ids.NewULID(), ids.NewULID()
	p := MediatePosting(b, poster, taker, MediationSplit{Taker: 10, Poster: 5})
	requireBalanced(t, p)
	require.Equal(t, "bounty:"+b+":mediate", p.Key)
	require.Len(t, p.Legs, 2)
	net, _ := p.Deltas()
	require.EqualValues(t, -15, net[UserFrozen(poster)])
	require.EqualValues(t, 10, net[UserAvailable(taker)])
	require.EqualValues(t, 5, net[UserAvailable(poster)])
	require.EqualValues(t, 0, Consumption(p))

	all := MediatePosting(b, poster, taker, MediationSplit{Taker: 10, Poster: 0})
	requireBalanced(t, all)
	require.Len(t, all.Legs, 1, "no leg of 0 points")
}

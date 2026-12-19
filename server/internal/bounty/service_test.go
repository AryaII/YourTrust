package bounty

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func TestFR_BT_1_E47_DayBoundsBeijing(t *testing.T) {
	for _, c := range []struct {
		now        time.Time
		start, end string
	}{
		{time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC), "2027-01-04T16:00:00Z", "2027-01-05T16:00:00Z"},    // 10:00 Beijing
		{time.Date(2027, 1, 5, 15, 59, 59, 0, time.UTC), "2027-01-04T16:00:00Z", "2027-01-05T16:00:00Z"}, // 23:59:59 Beijing
		{time.Date(2027, 1, 5, 16, 0, 0, 0, time.UTC), "2027-01-05T16:00:00Z", "2027-01-06T16:00:00Z"},   // midnight Beijing
		{time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC), "2026-12-31T16:00:00Z", "2027-01-01T16:00:00Z"}, // year change
	} {
		s, e := DayBounds(c.now)
		assert.Equal(t, c.start, s.UTC().Format(time.RFC3339), c.now)
		assert.Equal(t, c.end, e.UTC().Format(time.RFC3339), c.now)
	}
}

func TestFR_BT_1_ReputationTiersFromSeed(t *testing.T) {
	var tiers []reputationTier
	seed := `[{"reward_lt": 100, "min_reputation": 0}, {"reward_lt": 1000, "min_reputation": 20}, {"reward_gte": 1000, "min_reputation": 40}]`
	require.NoError(t, json.Unmarshal([]byte(seed), &tiers))
	for reward, want := range map[int64]int64{10: 0, 99: 0, 100: 20, 999: 20, 1000: 40, 10000: 40} {
		got, err := tierFor(tiers, reward)
		require.NoError(t, err)
		assert.Equalf(t, want, got, "reward %d", reward)
	}
	_, err := tierFor(tiers[:2], 5000)
	assert.Error(t, err, "a gap in the tier table is a configuration error, not a silent 0")
}

// E1: the amount that must be available is reward + fee + floor(reward×20/100) for mode=human.
func TestFR_BT_1_E1_RequiredAmount(t *testing.T) {
	for reward, hold := range map[int64]int64{10: 2, 14: 2, 15: 3, 99: 19, 100: 20, 10000: 2000} {
		assert.Equalf(t, hold, ledger.CompensationHold(reward, 10+9+1), "reward %d", reward)
		p := ledger.PublishPosting("01ARZ3NDEKTSV4RRFFQ69G5FAV", "01ARZ3NDEKTSV4RRFFQ69G5FAW", reward, 1, hold)
		_, out := p.Deltas()
		assert.Equalf(t, reward+1+hold, out[ledger.UserAvailable("01ARZ3NDEKTSV4RRFFQ69G5FAW")], "reward %d", reward)
	}
}

func TestFR_BT_1_AllowedActions(t *testing.T) {
	type A = oapi.BountyDetailAllowedActions
	poster, taker, other := oapi.BountyDetailMyRolePoster, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailMyRoleOther
	assert.Equal(t, []A{oapi.BountyDetailAllowedActionsCancel}, AllowedActions(StatusOpen, poster))
	assert.Equal(t, []A{oapi.BountyDetailAllowedActionsTake}, AllowedActions(StatusOpen, other))
	assert.Equal(t, []A{oapi.BountyDetailAllowedActionsSubmit}, AllowedActions(StatusInProgress, taker))
	assert.Equal(t, []A{oapi.BountyDetailAllowedActionsAccept, oapi.BountyDetailAllowedActionsReject},
		AllowedActions(StatusPendingAcceptance, poster))
	assert.Equal(t, []A{oapi.BountyDetailAllowedActionsAcceptResult, oapi.BountyDetailAllowedActionsRequestArbitration},
		AllowedActions(StatusRejected, taker))
	for _, s := range []Status{StatusAIPrecheck, StatusArbitrating, StatusCompleted, StatusRefunded, StatusCancelled} {
		for _, r := range []oapi.BountyDetailMyRole{poster, taker, other} {
			assert.Emptyf(t, AllowedActions(s, r), "%s/%s", s, r)
		}
	}
}

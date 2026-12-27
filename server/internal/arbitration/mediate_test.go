package arbitration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// mediationParams is fakeParams plus the JSON ratio list (nil = missing).
type mediationParams struct {
	fakeParams
	ratios any
}

func (m mediationParams) JSON(_ context.Context, key string, v any) error {
	if key != KeyMediationRatios || m.ratios == nil {
		return errors.New("missing " + key)
	}
	b, err := json.Marshal(m.ratios)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// FR-AR-3: the seeded mediation configuration loads (ratios 70/60/50, 48 h rounds, 48 h deciding); ratios that are not
// three of the contract's values, and hours outside 1..8760, are refused.
func TestFR_AR_3_LoadMediation(t *testing.T) {
	ints := fakeParams{KeyMediationRoundHours: 48, KeyDecidingHours: 48}
	cfg, err := (&Service{Params: mediationParams{ints, []int{70, 60, 50}}}).LoadMediation(context.Background())
	require.NoError(t, err)
	assert.Equal(t, [MaxRounds]int16{70, 60, 50}, cfg.Ratios)
	assert.Equal(t, 48*time.Hour, cfg.RoundTime)
	assert.Equal(t, 48*time.Hour, cfg.DecidingTime)

	for name, p := range map[string]mediationParams{
		"no ratios":        {ints, nil},
		"two ratios":       {ints, []int{70, 60}},
		"ratio 65":         {ints, []int{70, 65, 50}},
		"ratio 100":        {ints, []int{100, 60, 50}},
		"reversed":         {ints, []int{50, 60, 70}},
		"repeated":         {ints, []int{70, 70, 70}},
		"four ratios":      {ints, []int{70, 60, 50, 50}},
		"not a list":       {ints, "70,60,50"},
		"round 0 hours":    {fakeParams{KeyMediationRoundHours: 0, KeyDecidingHours: 48}, []int{70, 60, 50}},
		"no deciding time": {fakeParams{KeyMediationRoundHours: 48}, []int{70, 60, 50}},
	} {
		_, err := (&Service{Params: p}).LoadMediation(context.Background())
		assert.Error(t, err, name)
	}
}

// FR-AR-3: the body is {"response": "accept"|"reject"}; anything else is 400 VALIDATION_FAILED.
func TestFR_AR_3_ParseMediation(t *testing.T) {
	for _, r := range []string{RespAccept, RespReject} {
		got, err := ParseMediation([]byte(`{"response":"` + r + `"}`))
		require.NoError(t, err)
		assert.Equal(t, r, got)
	}
	for _, body := range []string{``, `[]`, `{}`, `{"response":"maybe"}`, `{"response":1}`, `{"response":"ACCEPT"}`} {
		_, err := ParseMediation([]byte(body))
		var pe *yterr.Error
		require.ErrorAs(t, err, &pe, body)
		assert.Equal(t, 400, pe.Status, body)
	}
}

// FR-AR-3, E8: a party that has not answered the current round may accept, and reject as well until the deadline; at
// or after the deadline only accept (the deemed acceptance holds); a party that answered and an arbitrator get nothing.
func TestFR_AR_3_E8_MediationActions(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	rej := RespReject
	open := arbitrationdb.ArbitrationRound{N: 1, Ratio: 70, Deadline: now.Add(time.Hour)}
	both := []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsMediationAccept, oapi.ArbitrationViewAllowedActionsMediationReject}
	acceptOnly := []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsMediationAccept}

	assert.Equal(t, both, mediationActions(open, oapi.ArbitrationViewMyRolePoster, now))
	assert.Equal(t, both, mediationActions(open, oapi.ArbitrationViewMyRoleTaker, now))
	assert.Empty(t, mediationActions(open, oapi.ArbitrationViewMyRoleArbitrator, now))

	over := open
	over.Deadline = now
	assert.Equal(t, acceptOnly, mediationActions(over, oapi.ArbitrationViewMyRoleTaker, now))

	answered := open
	answered.PosterResp = &rej
	assert.Empty(t, mediationActions(answered, oapi.ArbitrationViewMyRolePoster, now))
	assert.Equal(t, both, mediationActions(answered, oapi.ArbitrationViewMyRoleTaker, now))
}

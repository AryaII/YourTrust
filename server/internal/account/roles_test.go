package account

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestFR_AC_6_ParseRoleSwitch: enabled must be a JSON boolean; anything else is 400 on enabled.
func TestFR_AC_6_ParseRoleSwitch(t *testing.T) {
	on, err := ParseRoleSwitch([]byte(`{"enabled": true}`))
	require.NoError(t, err)
	require.True(t, on)
	off, err := ParseRoleSwitch([]byte(`{"enabled":false}`))
	require.NoError(t, err)
	require.False(t, off)
	for _, body := range []string{`{}`, `{"enabled":"true"}`, `{"enabled":1}`, `{"enabled":null}`, `[]`, `x`} {
		_, err := ParseRoleSwitch([]byte(body))
		var ye *yterr.Error
		require.True(t, errors.As(err, &ye), body)
		require.Equal(t, http.StatusBadRequest, ye.Status, body)
		require.Equal(t, oapi.VALIDATIONFAILED, ye.Code, body)
	}
}

// TestFR_AC_6_GapMessage: the 403 names every gap with numbers (说明差距) and carries them in details.gaps.
func TestFR_AC_6_GapMessage(t *testing.T) {
	d := "health"
	err := gapError(true, unmet([]condition{{Requirement: GapReviewer}, numCondition(GapReputation, &d, 80, 62), numCondition(GapReviews, nil, 5, 2)}))
	var ye *yterr.Error
	require.True(t, errors.As(err, &ye))
	require.Equal(t, http.StatusForbidden, ye.Status)
	require.Equal(t, oapi.FORBIDDEN, ye.Code)
	require.Equal(t, "暂不满足仲裁员资格：需要先开启评审员；需要至少一个领域信誉达到 80，目前最高 62，还差 18；需要完成 5 次评审，目前 2 次，还差 3 次", ye.Message)
	gaps := ye.Details.(map[string]any)["gaps"].([]Gap)
	require.Len(t, gaps, 3)
	require.Equal(t, int64(18), *gaps[1].Missing)
	require.Equal(t, "health", *gaps[1].Domain)

	err = gapError(false, unmet([]condition{numCondition(GapReputation, nil, 60, 0)}))
	require.True(t, errors.As(err, &ye))
	require.Equal(t, "暂不满足评审员资格：需要至少一个领域信誉达到 60，目前最高 0，还差 60", ye.Message)
}

// TestFR_AC_6_UnmetConditions (CI-O-005): a condition is met at the threshold exactly; the gaps are the unmet
// conditions in their order, with missing = required − current; met ones are left out.
func TestFR_AC_6_UnmetConditions(t *testing.T) {
	require.True(t, numCondition(GapReputation, nil, 60, 60).Met)
	require.False(t, numCondition(GapReputation, nil, 60, 59).Met)
	gaps := unmet([]condition{{Requirement: GapReviewer, Met: true}, numCondition(GapReputation, nil, 80, 80), numCondition(GapReviews, nil, 5, 3)})
	require.Len(t, gaps, 1)
	require.Equal(t, GapReviews, gaps[0].Requirement)
	require.Equal(t, int64(2), *gaps[0].Missing)
	require.Nil(t, unmet([]condition{numCondition(GapReputation, nil, 60, 61)}))
}

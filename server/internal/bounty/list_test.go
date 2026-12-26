package bounty

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func parseQuery(t *testing.T, q string) (ListFilter, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/api/v1/bounties?"+q, nil)
	return ParseListQuery(c)
}

// CI-C-011, CI-O-004: the defaults (newest, no mode, no mine) and each accepted value.
func TestFR_BT_1_ParseListQueryModeSortMine(t *testing.T) {
	f, err := parseQuery(t, "")
	require.NoError(t, err)
	assert.Equal(t, oapi.Newest, f.Sort)
	assert.Nil(t, f.Mode)
	assert.Nil(t, f.Mine)

	for _, m := range []string{"human", "ai"} {
		f, err = parseQuery(t, "mode="+m)
		require.NoError(t, err)
		require.NotNil(t, f.Mode)
		assert.Equal(t, m, *f.Mode)
	}
	for _, o := range []oapi.ListBountiesParamsSort{oapi.Newest, oapi.RewardDesc, oapi.DeadlineAsc} {
		f, err = parseQuery(t, "sort="+string(o))
		require.NoError(t, err)
		assert.Equal(t, o, f.Sort)
	}
	for _, m := range []oapi.ListBountiesParamsMine{oapi.Posted, oapi.Taken} {
		f, err = parseQuery(t, "mine="+string(m))
		require.NoError(t, err)
		require.NotNil(t, f.Mine)
		assert.Equal(t, m, *f.Mine)
	}

	_, err = parseQuery(t, "mode=x&sort=x&mine=x")
	var e *yterr.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, oapi.VALIDATIONFAILED, e.Code)
}

// CI-O-004: a guest (viewer "") who asks for mine gets LOGIN_REQUIRED before anything is read.
func TestFR_BT_1_ListMineNeedsLogin(t *testing.T) {
	s := &Service{}
	for _, m := range []oapi.ListBountiesParamsMine{oapi.Posted, oapi.Taken} {
		_, err := s.List(context.Background(), nil, "", ListFilter{Mine: &m, Sort: oapi.Newest, Page: 1, PageSize: 20})
		assert.ErrorIs(t, err, yterr.ErrLoginRequired, m)
	}
}

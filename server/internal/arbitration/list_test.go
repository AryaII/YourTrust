package arbitration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
)

func parseQuery(t *testing.T, q string) (ListFilter, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/arbitrations?"+q, nil)
	return ParseListFilter(c)
}

// TestFR_AC_7_ListMyArbitrations_ParseFilter: role is required (arbitrator | party, case-sensitive); paging defaults to
// page 1 of 20 and is bounded (page ≥ 1, page_size 1–50); every bad field is one 400 VALIDATION_FAILED.
func TestFR_AC_7_ListMyArbitrations_ParseFilter(t *testing.T) {
	f, err := parseQuery(t, "role=party")
	require.NoError(t, err)
	assert.Equal(t, ListFilter{Role: ListRoleParty, Page: 1, PageSize: 20}, f)
	f, err = parseQuery(t, "role=arbitrator&page=3&page_size=50")
	require.NoError(t, err)
	assert.Equal(t, ListFilter{Role: ListRoleArbitrator, Page: 3, PageSize: 50}, f)

	for _, q := range []string{"", "role=", "role=Party", "role=poster", "role=party&page=0", "role=party&page=-1",
		"role=party&page_size=0", "role=party&page_size=51", "role=party&page=x", "role=party&page=10001"} {
		_, err := parseQuery(t, q)
		var e *yterr.Error
		require.True(t, errors.As(err, &e), q)
		assert.Equal(t, http.StatusBadRequest, e.Status, q)
	}
	_, err = parseQuery(t, "role=x&page=0&page_size=99")
	var e *yterr.Error
	require.True(t, errors.As(err, &e))
	assert.Len(t, e.Details.(map[string]any)["fields"], 3, "every bad field is reported")
}

// TestFR_AC_7_ListMyArbitrations_PartyRole: the dissenter of kind review, the applicant (taker) or the poster of kind
// bounty.
func TestFR_AC_7_ListMyArbitrations_PartyRole(t *testing.T) {
	me, other := "01JAAAAAAAAAAAAAAAAAAAAAAA", "01JAAAAAAAAAAAAAAAAAAAAAAB"
	assert.Equal(t, "dissenter", partyRole(KindReview, &me, me))
	assert.Equal(t, "taker", partyRole(KindBounty, &me, me))
	assert.Equal(t, "poster", partyRole(KindBounty, &other, me))
	assert.Equal(t, "poster", partyRole(KindBounty, nil, me))
}

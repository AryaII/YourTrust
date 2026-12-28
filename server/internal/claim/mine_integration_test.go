//go:build integration

package claim

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

func (h *favHarness) myClaims(user, query string) oapi.ClaimPage {
	h.t.Helper()
	w := h.do(http.MethodGet, "/api/v1/me/claims"+query, user, "", nil)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(h.t, "ClaimPage", w.Body.Bytes())
	require.Contains(h.t, w.Body.String(), `"items":[`, "items is an array, never null")
	var p oapi.ClaimPage
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	return p
}

// TestFR_AC_7_MyClaimsNewestFirstFoldedIncluded_Integration: 我发起的 lists the caller's own claims, the folded one
// included (status folded), newest first, and nobody else's; paging gives has_more and the oldest on page 2; a user
// without claims gets an empty page with total 0.
func TestFR_AC_7_MyClaimsNewestFirstFoldedIncluded_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	ctx := context.Background()
	u := testenv.NewUser(t, h.pool, "human")
	other := testenv.NewUser(t, h.pool, "human")
	oldest := testenv.NewClaim(t, h.pool, u, false).ID
	folded := testenv.NewClaim(t, h.pool, u, true).ID
	newest := testenv.NewClaim(t, h.pool, u, false).ID
	testenv.NewClaim(t, h.pool, other, false)
	for i, id := range []string{oldest, folded, newest} {
		_, err := h.pool.Exec(ctx, `UPDATE claims SET created_at = now() - make_interval(mins => $2) WHERE id = $1`, id, 10-i)
		require.NoError(t, err)
	}

	p := h.myClaims(u, "")
	require.Equal(t, 3, *p.Total)
	require.Len(t, p.Items, 3)
	require.Equal(t, []string{newest, folded, oldest}, []string{p.Items[0].Id, p.Items[1].Id, p.Items[2].Id})
	require.Equal(t, oapi.ClaimSummaryStatusFolded, p.Items[1].Status, "the author sees their folded claim")
	require.False(t, p.HasMore)

	p1 := h.myClaims(u, "?page=1&page_size=2")
	require.Len(t, p1.Items, 2)
	require.True(t, p1.HasMore)
	p2 := h.myClaims(u, "?page=2&page_size=2")
	require.Len(t, p2.Items, 1)
	require.Equal(t, oldest, p2.Items[0].Id)
	require.False(t, p2.HasMore)

	none := h.myClaims(testenv.NewUser(t, h.pool, "human"), "")
	require.Equal(t, 0, *none.Total)
	require.Empty(t, none.Items)
}

// TestFR_AC_7_MyClaimsGuestBannedBadPage_Integration: a guest gets 401 LOGIN_REQUIRED; a banned author may still read
// the list (a read, like 我的收藏); a bad page_size is 400 VALIDATION_FAILED.
func TestFR_AC_7_MyClaimsGuestBannedBadPage_Integration(t *testing.T) {
	h := newFavHarness(t, 0, nil)
	u := testenv.NewUser(t, h.pool, "human")
	testenv.NewClaim(t, h.pool, u, false)

	w := h.do(http.MethodGet, "/api/v1/me/claims", "", "", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Body.String(), "LOGIN_REQUIRED")

	w = h.do(http.MethodGet, "/api/v1/me/claims?page_size=51", u, "", nil)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "VALIDATION_FAILED")

	h.accts.Ban(u)
	require.Equal(t, 1, *h.myClaims(u, "").Total)
}

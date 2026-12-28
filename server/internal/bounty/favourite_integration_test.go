//go:build integration

package bounty

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// BountyDetail.my_favourite_id (CI-A-029 (1)): the caller's own favourite of the bounty, whatever the caller's role;
// null (sent, not left out) when the caller has not saved it, also when someone else has.
func TestFR_CL_7_GetBountyMyFavouriteID_Integration(t *testing.T) {
	h := newHarness(t)
	poster, other := h.user(), h.user()
	h.fund(poster, 1000)
	id := h.published(poster, 100)
	fav := ids.NewULID()
	_, err := h.pool.Exec(context.Background(),
		`INSERT INTO favourites (id, user_id, target_type, target_id) VALUES ($1, $2, 'bounty', $3)`, fav, other, id)
	require.NoError(t, err)

	w := h.get(other, id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	d := decode[oapi.BountyDetail](t, w)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, d.MyRole)
	require.NotNil(t, d.MyFavouriteId)
	assert.Equal(t, fav, *d.MyFavouriteId)

	w = h.get(poster, id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, decode[oapi.BountyDetail](t, w).MyFavouriteId, "another user's favourite is not the poster's")
	assert.Contains(t, w.Body.String(), `"my_favourite_id":null`)

	mine := ids.NewULID()
	_, err = h.pool.Exec(context.Background(),
		`INSERT INTO favourites (id, user_id, target_type, target_id) VALUES ($1, $2, 'bounty', $3)`, mine, poster, id)
	require.NoError(t, err)
	d = decode[oapi.BountyDetail](t, h.get(poster, id))
	require.NotNil(t, d.MyFavouriteId)
	assert.Equal(t, mine, *d.MyFavouriteId, "the poster's own favourite")

	// a guest (no caller id; the HTTP route answers 401 before this) gets null, never someone's favourite
	cfg, err := h.svc.SubmitConfig(context.Background())
	require.NoError(t, err)
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		g, err := h.svc.Get(context.Background(), tx, cfg, "", id, h.clk.Now())
		assert.Nil(t, g.MyFavouriteId)
		return err
	}))
}

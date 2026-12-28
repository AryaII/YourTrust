//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_7_BountyDetailMyFavouriteID_Integration (CI-A-029 (1)): on the production wiring (sqlDirectory over
// claim.FavouriteID), getBounty returns the id addFavourite gave the caller, null for another user, and null again
// after removeFavourite; every body matches the contract.
func TestFR_CL_7_BountyDetailMyFavouriteID_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := loadContract(t)

	poster := testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, poster, false).ID
	// a cancelled bounty (hold released): no scan of another test moves it, and it balances the ledger as it is
	bountyID := ids.NewULID()
	_, err := pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold, hold_state,
		acceptance_criteria, status, deadline)
		VALUES ($1, $2, $3, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'cancelled', now() + interval '2 days')`,
		bountyID, claimID, poster)
	require.NoError(t, err)

	access := func(user string) string {
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		return pair.Access
	}
	do := func(token, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet {
			req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		}
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	schema := c.ids["getBounty"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	myFavourite := func(token string) *string {
		t.Helper()
		w := do(token, http.MethodGet, "/api/v1/bounties/"+bountyID, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var raw any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
		require.NoError(t, schema.VisitJSON(raw), "getBounty body matches the contract")
		var d struct {
			MyFavouriteID *string `json:"my_favourite_id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		require.Contains(t, w.Body.String(), `"my_favourite_id":`)
		return d.MyFavouriteID
	}

	u, other := access(testenv.NewUser(t, pool, "human")), access(testenv.NewUser(t, pool, "human"))
	require.Nil(t, myFavourite(u))
	w := do(u, http.MethodPost, "/api/v1/favourites", `{"target_type":"bounty","target_id":"`+bountyID+`"}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var fav struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &fav))
	require.NotEmpty(t, fav.ID)

	got := myFavourite(u)
	require.NotNil(t, got)
	require.Equal(t, fav.ID, *got)
	require.Nil(t, myFavourite(other), "another user's favourite is not shown")
	require.Nil(t, myFavourite(access(poster)))

	w = do(u, http.MethodDelete, "/api/v1/favourites/"+fav.ID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Nil(t, myFavourite(u), "null again after removeFavourite")
}

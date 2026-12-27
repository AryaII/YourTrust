//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_AC_7_ProfileCountsProductionWiring_Integration: on the production wiring (accountAuthors over
// claim.AuthorCounts) a guest sees what they could open: 2 claims (a folded one is not counted) and 2 evidence items
// (a folded item and an active item on a folded claim are not counted); the body matches the contract.
func TestFR_AC_7_ProfileCountsProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{})
	c := loadContract(t)

	u := testenv.NewUser(t, pool, "human")
	other := testenv.NewUser(t, pool, "human")
	open1 := testenv.NewClaim(t, pool, u, false).ID
	testenv.NewClaim(t, pool, u, false)
	testenv.NewClaim(t, pool, u, true)
	foldedOfOther := testenv.NewClaim(t, pool, other, true).ID
	openOfOther := testenv.NewClaim(t, pool, other, false).ID
	evidence := func(claimID, status string) {
		_, err := pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, status)
			VALUES ($1, $2, $3, 'support', '证据', 'https://example.org/e', $4)`, ids.NewULID(), claimID, u, status)
		require.NoError(t, err)
	}
	evidence(open1, "active")
	evidence(openOfOther, "active")
	evidence(openOfOther, "folded")
	evidence(foldedOfOther, "active")

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/users/"+u, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var raw any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	schema := c.ids["getUserProfile"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	require.NoError(t, schema.VisitJSON(raw), "200 body matches the contract")
	var p struct {
		Claims    int `json:"claims_count"`
		Evidences int `json:"evidences_count"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, 2, p.Claims)
	require.Equal(t, 2, p.Evidences)
}

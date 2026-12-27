//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_AC_6_ArbitratorSwitchProductionWiring_Integration: on the production wiring (accountReviews over
// review.CompletedReviews), completed reviews are votes cast on closed panels: an assigned-but-unvoted task on a
// closed panel does not count. 4 completed → 403 with current 4; the fifth → 200 and the body matches the contract.
func TestFR_AC_6_ArbitratorSwitchProductionWiring_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pcfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	c := loadContract(t)

	u := testenv.NewUser(t, pool, "human")
	_, err = pool.Exec(ctx, `UPDATE users SET is_reviewer = true WHERE id = $1`, u)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'health', 85)`, ids.NewULID(), u)
	require.NoError(t, err)
	claimID := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), true).ID // folded: no scan picks it up
	vote := func(status string) {
		panel := ids.NewULID()
		_, err := pool.Exec(ctx, `INSERT INTO review_panels (id, claim_id, status) VALUES ($1, $2, 'closed')`, panel, claimID)
		require.NoError(t, err)
		if status == "voted" {
			_, err = pool.Exec(ctx, `INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at)
				VALUES ($1, $2, $3, 'voted', 'insufficient', '测试评审记录', now())`, ids.NewULID(), panel, u)
		} else {
			_, err = pool.Exec(ctx, `INSERT INTO review_votes (id, panel_id, reviewer_id, status) VALUES ($1, $2, $3, 'recused')`,
				ids.NewULID(), panel, u)
		}
		require.NoError(t, err)
	}
	for range 4 {
		vote("voted")
	}
	vote("recused")

	pair, err := (&account.Tokens{Secret: []byte(testSecret), Clock: clk}).Issue(u, "human", 0, time.Hour)
	require.NoError(t, err)
	on := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/arbitrator", strings.NewReader(`{"enabled":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pair.Access)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	w := on()
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"requirement":"reviews"`)
	require.Contains(t, w.Body.String(), `"current":4`)

	vote("voted")
	w = on()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var raw any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	schema := c.ids["switchArbitrator"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	require.NoError(t, schema.VisitJSON(raw), "200 body matches the contract")
	require.Contains(t, w.Body.String(), `"is_arbitrator":true`)
}

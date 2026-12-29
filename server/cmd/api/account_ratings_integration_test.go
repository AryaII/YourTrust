//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_BT_8_ProfileServiceRatingProductionWiring_Integration: on the production wiring (accountRatings over
// bounty.RatingWindow and bounty.ServiceRatingOf) a guest sees the ratings u may see: one whose 7-day window closed
// (5 stars) and one u answered with a rating of its own (4 stars); a rating inside the window that u has not answered
// (1 star) is not counted. count 2, average 4.5; a user with no ratings has count 0 and no average.
func TestFR_BT_8_ProfileServiceRatingProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clock.Real{})
	c := loadContract(t)

	u := testenv.NewUser(t, pool, "human")
	completed := func(poster string, at time.Time) string {
		t.Helper()
		claimID := testenv.NewClaim(t, pool, poster, false).ID
		id := ids.NewULID()
		_, err := pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold,
			hold_state, acceptance_criteria, status, deadline)
			VALUES ($1, $2, $3, $4, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'completed', now() + interval '2 days')`,
			id, claimID, poster, u)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO bounty_events (id, bounty_id, from_status, to_status, actor_type, actor_id, reason, created_at)
			VALUES ($1, $2, 'pending_acceptance', 'completed', 'user', $3, 'accepted', $4)`, ids.NewULID(), id, poster, at)
		require.NoError(t, err)
		return id
	}
	rate := func(bountyID, from, to string, stars int) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO service_ratings (id, bounty_id, from_user, to_user, stars) VALUES ($1, $2, $3, $4, $5)`,
			ids.NewULID(), bountyID, from, to, stars)
		require.NoError(t, err)
	}
	p1, p2, p3 := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	rate(completed(p1, time.Now().Add(-10*24*time.Hour)), p1, u, 5) // window closed: visible
	hidden := completed(p2, time.Now())
	rate(hidden, p2, u, 1) // inside the window, u has not rated back: hidden
	answered := completed(p3, time.Now())
	rate(answered, p3, u, 4)
	rate(answered, u, p3, 3) // u rated back: visible to u

	schema := c.ids["getUserProfile"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	profile := func(id string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/users/"+id, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var raw map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
		require.NoError(t, schema.VisitJSON(any(raw)), "200 body matches the contract")
		return raw
	}
	require.Equal(t, map[string]any{"count": float64(2), "average": 4.5}, profile(u)["service_rating"])
	require.Equal(t, map[string]any{"count": float64(0)}, profile(testenv.NewUser(t, pool, "human"))["service_rating"])
}

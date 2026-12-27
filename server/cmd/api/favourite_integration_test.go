//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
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

// TestFR_CL_7_BountyFavouriteProductionWiring_Integration: on the production wiring (claimBounties over
// bounty.TakerOf), a bounty without a taker (cancelled) can be saved and an unknown bounty id is 400; the 201 body matches
// the contract. With a pool of 2 connections, 12 users save the same bounty at once and all get 201 (the bounty check
// runs on the idempotency transaction, never on a second pool connection, AGENTS.md §8).
func TestFR_CL_7_BountyFavouriteProductionWiring_Integration(t *testing.T) {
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
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := loadContract(t)

	poster := testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, poster, false).ID
	// A cancelled bounty (hold released): it exists and can be saved, and no scan of another test that walks the
	// whole shared database moves it (an open unfunded bounty would fail their deadline scan's B3 posting).
	bountyID := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold, hold_state,
		acceptance_criteria, status, deadline)
		VALUES ($1, $2, $3, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'cancelled', now() + interval '2 days')`,
		bountyID, claimID, poster)
	require.NoError(t, err)

	access := func(user string) string { // on the test goroutine only (require)
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		return pair.Access
	}
	// save makes no require call, so the goroutines below may use it.
	save := func(token, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/favourites",
			strings.NewReader(`{"target_type":"bounty","target_id":"`+target+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}

	u := access(testenv.NewUser(t, pool, "human"))
	w := save(u, bountyID)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var raw any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	schema := c.ids["addFavourite"].Op.Responses.Status(http.StatusCreated).Value.Content["application/json"].Schema.Value
	require.NoError(t, schema.VisitJSON(raw), "201 body matches the contract")
	require.Contains(t, w.Body.String(), `"target_type":"bounty"`)

	w = save(u, ids.NewULID())
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"field":"target_id"`)

	users := make([]string, 12)
	for i := range users {
		users[i] = access(testenv.NewUser(t, pool, "human"))
	}
	res := make([]*httptest.ResponseRecorder, len(users))
	var wg sync.WaitGroup
	for i := range users {
		wg.Add(1)
		go func(i int) { defer wg.Done(); res[i] = save(users[i], bountyID) }(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("addFavourite did not finish within 30 s: pool exhausted")
	}
	for _, w := range res {
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	var rows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM favourites WHERE target_id = $1`, bountyID).Scan(&rows))
	require.Equal(t, 13, rows)
}

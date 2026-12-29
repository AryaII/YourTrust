//go:build integration

package main

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// aWrites are the user writes of module A (bounty, ledger). Each is mounted behind auth.RequireActive (CI-B-001,
// CI-A-002). The topup callback is not here: it is authenticated by the gateway signature, not by a user.
var aWrites = []string{
	"createBounty", "cancelBounty", "takeBounty", "submitBountyEvidence", "acceptBountyResult", "rejectBountyResult",
	"acceptRejection", "createTopup", "tipEvidence", "rateBounty",
}

// TestCI_A_002_BannedWritesRefused_Integration: on the production wiring, a banned account (users.status, read from
// PostgreSQL) gets 403 ACCOUNT_BANNED "账号已被封禁" on every write of module A while its access token is still valid.
// The gate answers after exactly one query (the status read) and two Redis commands (the revocation check and the
// per-user limit script, CI-A-009 (2b); the limit parameter is cached by then): no idempotency key, transaction,
// ledger posting or outbox row. The contract lists the code for each operation. An
// active account on the same route is not refused by the gate.
func TestCI_A_002_BannedWritesRefused_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	dbc := &dbCounter{}
	pcfg.ConnConfig.Tracer = dbc
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	rc := &redisCounter{}
	if rdb != nil {
		rdb.AddHook(rc)
	}

	c := loadContract(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}

	byID := map[string]mountedRoute{}
	for _, r := range mountedRoutes(t, e, c) {
		byID[r.Op.ID] = r
	}
	// one admitted request first: it fills the gate's params cache (ratelimit.user_per_minute) and loads the limit
	// script into Redis, so the counts below are those of a warm gate
	warm, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
	require.NoError(t, err)
	w, _ := call(e, http.MethodGet, "/api/v1/wallet", "Bearer "+warm.Access)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	for _, id := range aWrites {
		t.Run(id, func(t *testing.T) {
			r, ok := byID[id]
			require.True(t, ok, "%s is not mounted", id)
			xe, _ := r.Op.Op.Extensions["x-errors"].([]any)
			require.Contains(t, xe, "ACCOUNT_BANNED", "%s: the contract lists ACCOUNT_BANNED", id)
			path := concretePath(r.Path)

			banned := testenv.NewUser(t, pool, "human")
			_, err := pool.Exec(ctx, `UPDATE users SET status = 'banned', banned_reason = 'test' WHERE id = $1`, banned)
			require.NoError(t, err)
			pair, err := tok.Issue(banned, "human", 0, time.Hour)
			require.NoError(t, err)

			dbc.queries.Store(0)
			rc.cmds.Store(0)
			w, eb := call(e, r.Method, path, "Bearer "+pair.Access)
			require.Equal(t, http.StatusForbidden, w.Code, "%s: banned (%s)", id, eb.Code)
			require.Equal(t, "ACCOUNT_BANNED", eb.Code, id)
			require.Equal(t, "账号已被封禁", eb.Message, id)
			checkErrorBody(t, c, r, w)
			require.EqualValues(t, 1, dbc.queries.Load(), "%s: only the status read may run", id)
			if rdb != nil {
				require.EqualValues(t, 2, rc.cmds.Load(), "%s: only the revocation check and the user limit may reach Redis", id)
			}
			var keys int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, banned).Scan(&keys))
			require.Zero(t, keys, "%s: no idempotency key stored", id)

			active := testenv.NewUser(t, pool, "human")
			pair, err = tok.Issue(active, "human", 0, time.Hour)
			require.NoError(t, err)
			w, eb = call(e, r.Method, path, "Bearer "+pair.Access)
			require.NotEqual(t, "ACCOUNT_BANNED", eb.Code, "%s: an active account passed the gate (%d)", id, w.Code)
			require.NotEqual(t, http.StatusUnauthorized, w.Code, "%s: an active account passed the gate", id)
		})
	}
}

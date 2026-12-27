//go:build integration

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// bWrites are the user writes of module B mounted so far, plus judgeSameClaim (no write, but each call may cost a
// model call, FR-PL-6). Each is behind auth.RequireActive (CI-B-001); logout is exempt (a banned user must be able to
// leave).
var bWrites = []string{"createClaim", "castVote", "removeLike", "createComment", "createEvidence", "presignUpload", "bindClaimSource",
	"judgeSameClaim"}

// TestCI_B_001_BannedWritesRefused_Integration: on the production wiring, a banned account with a still-valid access
// token gets 403 ACCOUNT_BANNED "账号已被封禁" on every write of module B, and nothing is stored (no idempotency key,
// no claim, no vote). An active account on the same route passes the gate. The contract lists the code.
func TestCI_B_001_BannedWritesRefused_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	c := loadContract(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}

	byID := map[string]mountedRoute{}
	for _, r := range mountedRoutes(t, e, c) {
		byID[r.Op.ID] = r
	}
	for _, id := range bWrites {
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

			w, eb := call(e, r.Method, path, "Bearer "+pair.Access)
			require.Equal(t, http.StatusForbidden, w.Code, "%s: banned (%s)", id, eb.Code)
			require.Equal(t, "ACCOUNT_BANNED", eb.Code, id)
			require.Equal(t, "账号已被封禁", eb.Message, id)
			checkErrorBody(t, c, r, w)
			var stored int
			require.NoError(t, pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM idempotency_keys WHERE user_id = $1) + (SELECT count(*) FROM claims WHERE creator_id = $1)
     + (SELECT count(*) FROM votes WHERE user_id = $1) + (SELECT count(*) FROM comments WHERE user_id = $1)
     + (SELECT count(*) FROM evidences WHERE author_id = $1) + (SELECT count(*) FROM claim_sources WHERE bound_by = $1)`, banned).Scan(&stored))
			require.Zero(t, stored, "%s: nothing stored for the banned account", id)

			active := testenv.NewUser(t, pool, "human")
			pair, err = tok.Issue(active, "human", 0, time.Hour)
			require.NoError(t, err)
			w, eb = call(e, r.Method, path, "Bearer "+pair.Access)
			require.NotEqual(t, "ACCOUNT_BANNED", eb.Code, "%s: an active account passed the gate (%d)", id, w.Code)
			require.NotEqual(t, http.StatusUnauthorized, w.Code, "%s: an active account passed the gate", id)
		})
	}
}

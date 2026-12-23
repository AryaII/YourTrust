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
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrCache_VoteInvalidatesCachedPage_Integration: on the production wiring (claim.PageCache adapted for module
// vote), a page that is cached shows a castVote, its replay-safe retry and a removeLike at once (FR-CL-4: stats
// within 5 s), because each drops the page after its commit and before it answers.
func TestNfrCache_VoteInvalidatesCachedPage_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	pair, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
	require.NoError(t, err)
	bearer := "Bearer " + pair.Access
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID

	do := func(method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if method != http.MethodGet {
			req.Header.Set("Authorization", bearer)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	guestVotes := func() int { // a guest reads the page: cached after the first read
		t.Helper()
		w := do(http.MethodGet, "/api/v1/claims/"+c, "", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		cached, err := rdb.Exists(context.Background(), claim.PageCacheKey(n, c)).Result()
		require.NoError(t, err)
		require.EqualValues(t, 1, cached, "the page is cached")
		return d.Claim.VoteCount
	}

	require.Zero(t, guestVotes())
	require.Zero(t, guestVotes())
	key := "k-" + ids.NewULID()
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"like","value":"like"}`, key).Code)
	require.Equal(t, 1, guestVotes())
	w := do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"like","value":"like"}`, key)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, guestVotes())
	require.Equal(t, http.StatusOK, do(http.MethodDelete, "/api/v1/claims/"+c+"/votes/like", "", "").Code)
	require.Zero(t, guestVotes())
}

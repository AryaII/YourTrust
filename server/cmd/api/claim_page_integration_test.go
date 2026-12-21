//go:build integration

package main

import (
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
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_3_ClaimPageProductionWiring_Integration: on the production wiring (wire, real JWTs, claimVotes over
// vote.Reader, RequireActive from the database), votes cast through castVote show on getClaim as two independent bars
// once the caller has a credibility vote, and a comment posted through createComment is listed by listComments.
func TestFR_CL_3_ClaimPageProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	u := testenv.NewUser(t, pool, "human")
	pair, err := tok.Issue(u, "human", 0, time.Hour)
	require.NoError(t, err)
	bearer := "Bearer " + pair.Access
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID

	do := func(method, path, body, authz string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	detail := func(authz string) oapi.ClaimDetail {
		w := do(http.MethodGet, "/api/v1/claims/"+c, "", authz)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return d
	}

	require.Nil(t, detail(bearer).Stats)
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"like","value":"like"}`, bearer).Code)
	require.Nil(t, detail(bearer).Stats, "a like does not open the stats")
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"credibility","value":"credible"}`, bearer).Code)
	require.Equal(t, &oapi.ClaimStats{LikeCount: 1, CredibleCount: 1}, detail(bearer).Stats)
	require.Equal(t, http.StatusOK, do(http.MethodDelete, "/api/v1/claims/"+c+"/votes/like", "", bearer).Code)
	d := detail(bearer)
	require.Equal(t, &oapi.ClaimStats{LikeCount: 0, CredibleCount: 1}, d.Stats, "removing the like leaves credibility")
	require.Nil(t, detail("").Stats, "guest")

	w := do(http.MethodPost, "/api/v1/claims/"+c+"/comments", `{"body":"生产装配下的评论"}`, bearer)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = do(http.MethodGet, "/api/v1/claims/"+c+"/comments", "", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var p oapi.CommentPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 1)
	require.Equal(t, "生产装配下的评论", p.Items[0].Body)
	require.Equal(t, 1, detail("").Claim.CommentCount)
}

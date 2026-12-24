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

// TestFR_CL_3_PartlyCredibleProductionWiring_Integration (CI-O-003): on the production wiring (real JWTs, the
// claim-page cache in Redis, castVote dropping it after commit), a partly_credible vote cast through castVote opens
// the stats and the AI summary, getClaim shows partly_credible_count at once although the page was cached before
// the vote, and a change to credible moves the count on the next read.
func TestFR_CL_3_PartlyCredibleProductionWiring_Integration(t *testing.T) {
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

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", bearer)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	detail := func() oapi.ClaimDetail {
		w := do(http.MethodGet, "/api/v1/claims/"+c, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return d
	}
	vote := func(value string) {
		w := do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"credibility","value":"`+value+`"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}

	d := detail() // caches the page
	require.Nil(t, d.Stats)
	require.False(t, d.AiSummaryAvailable)
	require.Equal(t, http.StatusForbidden, do(http.MethodGet, "/api/v1/claims/"+c+"/ai-summary", "").Code)

	vote("partly_credible")
	d = detail()
	one := 1
	require.Equal(t, wantStats(oapi.ClaimStats{PartlyCredibleCount: &one, ParticipantCount: 1}), d.Stats,
		"the cached page was dropped after the vote")
	require.Equal(t, oapi.MyVotesCredibility("partly_credible"), *d.MyVotes.Credibility)
	require.Equal(t, 1, d.Claim.VoteCount)
	require.True(t, d.AiSummaryAvailable)
	w := do(http.MethodGet, "/api/v1/claims/"+c+"/ai-summary", "")
	require.Equal(t, http.StatusServiceUnavailable, w.Code, "voted: the summary is being made, not 403")

	vote("credible")
	require.Equal(t, wantStats(oapi.ClaimStats{CredibleCount: 1, ParticipantCount: 1}), detail().Stats)
}

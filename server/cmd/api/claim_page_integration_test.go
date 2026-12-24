//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, ParticipantCount: 1}), detail(bearer).Stats)
	// CI-O-002: a dislike replaces the like; the cached page is dropped as for a like, so the next read shows it
	require.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"like","value":"dislike"}`, bearer).Code)
	d := detail(bearer)
	one := 1
	require.Equal(t, wantStats(oapi.ClaimStats{DislikeCount: &one, CredibleCount: 1, ParticipantCount: 1}), d.Stats, "the dislike replaced the like")
	require.True(t, *d.MyVotes.Dislike)
	require.False(t, d.MyVotes.Like)
	require.Equal(t, 2, d.Claim.VoteCount, "a dislike is a vote row")
	require.Equal(t, http.StatusOK, do(http.MethodDelete, "/api/v1/claims/"+c+"/votes/like", "", bearer).Code)
	d = detail(bearer)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 0, CredibleCount: 1, ParticipantCount: 1}), d.Stats, "removeLike removed the dislike, credibility stays")
	require.False(t, *d.MyVotes.Dislike)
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

// wantStats is the expected stats: dislike_count is always sent (CI-O-002), 0 unless the case sets it.
func wantStats(s oapi.ClaimStats) *oapi.ClaimStats {
	if s.DislikeCount == nil {
		z := 0
		s.DislikeCount = &z
	}
	if s.PartlyCredibleCount == nil { // always sent too (CI-O-003)
		z := 0
		s.PartlyCredibleCount = &z
	}
	return &s
}

// TestFR_CL_3_ClaimPagePoolOfTwo_Integration (AGENTS.md §8): on the production wiring the ban state is read from
// PostgreSQL through the pool (getClaim's viewer, listComments' viewer and RequireActive on createComment). With a
// pool of 2, 12 users each reading the page, the list and posting a comment at once all finish; a pool read taken
// inside the read transaction or the comment transaction would deadlock here.
func TestFR_CL_3_ClaimPagePoolOfTwo_Integration(t *testing.T) {
	testenv.PG(t) // skips without YT_TEST_PG_DSN, migrates up once
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID

	bearers := make([]string, 12)
	for i := range bearers {
		pair, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
		require.NoError(t, err)
		bearers[i] = "Bearer " + pair.Access
	}
	do := func(method, path, body, authz string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", authz)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w.Code
	}
	done := make(chan string, 3*len(bearers))
	for i, b := range bearers {
		go func(b string) { done <- fmt.Sprintf("detail %d", do(http.MethodGet, "/api/v1/claims/"+c, "", b)) }(b)
		go func(b string) {
			done <- fmt.Sprintf("list %d", do(http.MethodGet, "/api/v1/claims/"+c+"/comments", "", b))
		}(b)
		go func(i int, b string) {
			done <- fmt.Sprintf("comment %d", do(http.MethodPost, "/api/v1/claims/"+c+"/comments", fmt.Sprintf(`{"body":"连接池 %d"}`, i), b))
		}(i, b)
	}
	timeout := time.After(20 * time.Second)
	for range 3 * len(bearers) {
		select {
		case s := <-done:
			require.Contains(t, []string{"detail 200", "list 200", "comment 201"}, s)
		case <-timeout:
			t.Fatal("deadlock on a pool of 2 connections")
		}
	}
}

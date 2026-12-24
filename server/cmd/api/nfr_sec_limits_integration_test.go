//go:build integration

package main

// NFR-SEC per-user write limits on the production wiring (CI-B-011 (1), migration 0006): castVote and createComment
// admit ratelimit.vote_per_user_per_minute and ratelimit.comment_per_user_per_minute requests per user in any minute;
// one more is 429 RATE_LIMITED with Retry-After. The numbers are read from config_params, not from constants.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// limitPool is a pool of 10 connections: the dev PostgreSQL is shared by every agent, and 50 parallel writes on the
// default test pool of 40 could exhaust it (the E33 flake of 2026-12-22). Admitted requests wait for a connection.
func limitPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	_ = testenv.PG(t) // skip without YT_TEST_PG_DSN; one-time migration
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// postAs posts body to path as the bearer, with a fresh Idempotency-Key.
func postAs(e http.Handler, path, bearer, body string) *httptest.ResponseRecorder {
	return postKey(e, path, bearer, body, "k-"+ids.NewULID())
}

// postKey posts body to path as the bearer with Idempotency-Key key.
func postKey(e http.Handler, path, bearer, body, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

// userBurst sends n parallel posts as one user and returns how many were admitted. Every admitted one must be ok; every
// refused one must be 429 RATE_LIMITED with a Retry-After of 1..60 seconds.
func userBurst(t *testing.T, e http.Handler, path, bearer string, body func(i int) string, ok, n int) int {
	t.Helper()
	ws := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); ws[i] = postAs(e, path, bearer, body(i)) }()
	}
	wg.Wait()
	passed := 0
	for _, w := range ws {
		if w.Code != http.StatusTooManyRequests {
			require.Equal(t, ok, w.Code, w.Body.String())
			passed++
			continue
		}
		var eb errBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb))
		require.Equal(t, "RATE_LIMITED", eb.Code)
		require.Regexp(t, `^([1-9]|[1-5][0-9]|60)$`, w.Header().Get("Retry-After"))
	}
	return passed
}

// voteBodies mix every value; a dislike counts against the castVote limit as a like does (CI-O-002).
var voteBodies = []string{`{"kind":"like","value":"like"}`, `{"kind":"credibility","value":"credible"}`,
	`{"kind":"credibility","value":"not_credible"}`, `{"kind":"like","value":"dislike"}`}

func voteBody(i int) string    { return voteBodies[i%len(voteBodies)] }
func commentBody(i int) string { return `{"body":"限流测试评论 ` + strconv.Itoa(i) + `"}` }

// accessToken issues an access token for userID that the wiring's verifier accepts.
func accessToken(t *testing.T, clk clock.Clock, userID string) string {
	t.Helper()
	p, err := (&account.Tokens{Secret: []byte(testSecret), Clock: clk}).Issue(userID, "human", time.Hour, 24*time.Hour)
	require.NoError(t, err)
	return p.Access
}

// TestNfrSec_VoteCommentRateLimit_Integration: with the real Redis, 50 parallel castVote calls of one user let exactly
// ratelimit.vote_per_user_per_minute (30) through and 50 parallel createComment calls exactly
// ratelimit.comment_per_user_per_minute (10); another user is not affected; a minute later (fake clock) the user may
// vote and comment again. TestNfrSec_LimitKeepsReplays_Integration covers replays.
func TestNfrSec_VoteCommentRateLimit_Integration(t *testing.T) {
	pool := limitPool(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	other := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	votes, comments := "/api/v1/claims/"+c+"/votes", "/api/v1/claims/"+c+"/comments"

	require.EqualValues(t, param(t, pool, vote.VotePerMinuteKey), userBurst(t, e, votes, u, voteBody, http.StatusOK, 50), "castVote")
	require.EqualValues(t, param(t, pool, claim.CommentPerMinuteKey), userBurst(t, e, comments, u, commentBody, http.StatusCreated, 50), "createComment")
	require.Equal(t, http.StatusOK, postAs(e, votes, other, voteBody(0)).Code, "another user votes")
	require.Equal(t, http.StatusCreated, postAs(e, comments, other, commentBody(0)).Code, "another user comments")

	clk.Advance(61 * time.Second)
	require.Equal(t, http.StatusOK, postAs(e, votes, u, voteBody(1)).Code, "a minute later")
	require.Equal(t, http.StatusCreated, postAs(e, comments, u, commentBody(1)).Code, "a minute later")
}

// TestNfrSec_LimitKeepsReplays_Integration: the limits count executions, not requests (AGENTS.md §6, replay → same
// result). One vote and one comment with known keys, then the quota is used up; replaying the two keys still returns
// the stored 200 and 201 (Idempotent-Replayed), and 12 racing copies of one new key while the quota is full all get
// 429 or 409 REQUEST_IN_PROGRESS and leave no key behind, so the same key works once the window has moved on.
func TestNfrSec_LimitKeepsReplays_Integration(t *testing.T) {
	pool := limitPool(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	clk := clock.NewFake(time.Now().UTC())
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	votes, comments := "/api/v1/claims/"+c+"/votes", "/api/v1/claims/"+c+"/comments"
	vk, ck := "k-"+ids.NewULID(), "k-"+ids.NewULID()

	v1 := postKey(e, votes, u, voteBody(1), vk)
	require.Equal(t, http.StatusOK, v1.Code, v1.Body.String())
	c1 := postKey(e, comments, u, commentBody(1), ck)
	require.Equal(t, http.StatusCreated, c1.Code, c1.Body.String())
	vn, cn := int(param(t, pool, vote.VotePerMinuteKey)), int(param(t, pool, claim.CommentPerMinuteKey))
	require.Equal(t, vn-1, userBurst(t, e, votes, u, voteBody, http.StatusOK, vn+5))
	require.Equal(t, cn-1, userBurst(t, e, comments, u, commentBody, http.StatusCreated, cn+5))

	for i := 0; i < 3; i++ {
		w := postKey(e, votes, u, voteBody(1), vk)
		require.Equal(t, http.StatusOK, w.Code, "vote replay %d: %s", i, w.Body.String())
		require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
		require.JSONEq(t, v1.Body.String(), w.Body.String())
		w = postKey(e, comments, u, commentBody(1), ck)
		require.Equal(t, http.StatusCreated, w.Code, "comment replay %d: %s", i, w.Body.String())
		require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
		require.JSONEq(t, c1.Body.String(), w.Body.String())
	}

	fresh := "k-" + ids.NewULID()
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i] = postKey(e, comments, u, commentBody(99), fresh).Code }()
	}
	wg.Wait()
	for _, code := range codes {
		require.Contains(t, []int{http.StatusTooManyRequests, http.StatusConflict}, code)
	}
	var keys int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM idempotency_keys WHERE key = $1`, fresh).Scan(&keys))
	require.Zero(t, keys, "a refused request leaves no key")
	clk.Advance(61 * time.Second)
	require.Equal(t, http.StatusCreated, postKey(e, comments, u, commentBody(99), fresh).Code, "the same key runs once the window moved on")
}

// TestNfrSec_LimitsPoolOfTwo_Integration (AGENTS.md §8): on the production wiring with a pool of 2 connections and a
// cold params cache, 12 concurrent castVote and 12 concurrent createComment calls (12 users) all finish: the limit
// parameter is read before the transaction and the limiter inside it takes no pool connection.
func TestNfrSec_LimitsPoolOfTwo_Integration(t *testing.T) {
	_ = testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("needs YT_TEST_REDIS_ADDR")
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	users := make([]string, 12)
	for i := range users {
		users[i] = accessToken(t, clk, testenv.NewUser(t, pool, "human"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	codes := make([]int, 24)
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Add(2)
		go func() { defer wg.Done(); codes[2*i] = postAs(e, "/api/v1/claims/"+c+"/votes", u, voteBody(i)).Code }()
		go func() {
			defer wg.Done()
			codes[2*i+1] = postAs(e, "/api/v1/claims/"+c+"/comments", u, commentBody(i)).Code
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("pool of 2 starved: a write path holds one connection while it waits for another")
	}
	for i, code := range codes {
		want := http.StatusOK
		if i%2 == 1 {
			want = http.StatusCreated
		}
		require.Equal(t, want, code, "request %d", i)
	}
}

// TestNfrSec_VoteCommentRateLimitRedisDown_Integration: with Redis refusing connections both limits fall back to the
// in-process window at half the limit (architecture 11.3, stricter on writes), and the writes themselves still work
// from PostgreSQL.
func TestNfrSec_VoteCommentRateLimitRedisDown_Integration(t *testing.T) {
	pool := limitPool(t)
	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = broken.Close() })
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, broken, "nfrsec", clk)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	u := accessToken(t, clk, testenv.NewUser(t, pool, "human"))

	require.EqualValues(t, claim.FallbackLimit(param(t, pool, vote.VotePerMinuteKey)),
		userBurst(t, e, "/api/v1/claims/"+c+"/votes", u, voteBody, http.StatusOK, 50), "castVote")
	require.EqualValues(t, claim.FallbackLimit(param(t, pool, claim.CommentPerMinuteKey)),
		userBurst(t, e, "/api/v1/claims/"+c+"/comments", u, commentBody, http.StatusCreated, 50), "createComment")
}

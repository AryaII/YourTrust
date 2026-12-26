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
	"sync"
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

// TestFR_RV_1_ConcurrentEvidenceOpensOnePanel_Integration: 12 createEvidence requests on one claim at the same instant,
// on a pool of 2 connections (AGENTS.md §8), all answer 201 (no 40P01 between the evidence transactions' FOR SHARE
// locks and C1, which runs after the commit) and exactly one panel opens (review finding 5).
func TestFR_RV_1_ConcurrentEvidenceOpensOnePanel_Integration(t *testing.T) {
	withEnv(t, nil)
	_ = testenv.PG(t) // skip without YT_TEST_PG_DSN; one-time migration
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
	ctx := context.Background()
	for range 3 {
		u := testenv.NewUser(t, pool, "human")
		_, err := pool.Exec(ctx, `UPDATE users SET is_reviewer = true WHERE id = $1`, u)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'health', 80)`, ids.NewULID(), u)
		require.NoError(t, err)
	}
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	bearers := make([]string, 12)
	for i := range bearers {
		pair, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
		require.NoError(t, err)
		bearers[i] = "Bearer " + pair.Access
	}
	codes := make([]int, 12)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/"+c+"/evidences",
				strings.NewReader(fmt.Sprintf(`{"stance":"support","body":"并发证据 %d","source_url":"https://example.com/c/%d"}`, i, i)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
			req.Header.Set("Authorization", bearers[i])
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			codes[i] = w.Code
		}()
	}
	close(start)
	wg.Wait()
	for i, code := range codes {
		require.Equal(t, http.StatusCreated, code, "request %d: %v", i, codes)
	}
	var panels, open int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'open') FROM review_panels WHERE claim_id = $1`, c).
		Scan(&panels, &open))
	require.Equal(t, [2]int{1, 1}, [2]int{panels, open})
	var st string
	require.NoError(t, pool.QueryRow(ctx, `SELECT verdict_state FROM claims WHERE id = $1`, c).Scan(&st))
	require.Equal(t, "in_review", st)
}

// TestFR_RV_1_ProductionWiring_Integration: on the production wiring (wire, real JWTs, RequireActive from the
// database), the second evidence item opens a review panel at once (C1 after the createEvidence commit); the drawn
// reviewers see the task in listAssignedReviews with its ClaimSummary, vote through voteReview, and the third vote
// makes the claim provisional, which getClaim shows at once (the cached claim page is dropped).
func TestFR_RV_1_ProductionWiring_Integration(t *testing.T) {
	withEnv(t, nil)
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	ctx := context.Background()
	bearer := func(u string) string {
		pair, err := tok.Issue(u, "human", 0, time.Hour)
		require.NoError(t, err)
		return "Bearer " + pair.Access
	}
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
	for range 3 { // at least 3 eligible reviewers in the domain, whatever the shared database holds
		u := testenv.NewUser(t, pool, "human")
		_, err := pool.Exec(ctx, `UPDATE users SET is_reviewer = true WHERE id = $1`, u)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'health', 80)`, ids.NewULID(), u)
		require.NoError(t, err)
	}
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	state := func() string {
		w := do(http.MethodGet, "/api/v1/claims/"+c, "", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return string(d.Claim.VerdictState)
	}
	require.Equal(t, "no_verdict", state()) // also fills the claim-page cache
	for i := range 2 {
		w := do(http.MethodPost, "/api/v1/claims/"+c+"/evidences",
			fmt.Sprintf(`{"stance":"refute","body":"官方辟谣 %d","source_url":"https://example.com/n/%d"}`, i, i),
			bearer(testenv.NewUser(t, pool, "human")))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	require.Equal(t, "in_review", state(), "C1 right after the second evidence item")

	rows, err := pool.Query(ctx, `SELECT v.reviewer_id, v.id FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
		WHERE p.claim_id = $1 AND p.status = 'open' ORDER BY v.reviewer_id`, c)
	require.NoError(t, err)
	type task struct{ reviewer, id string }
	var tasks []task
	for rows.Next() {
		var tk task
		require.NoError(t, rows.Scan(&tk.reviewer, &tk.id))
		tasks = append(tasks, tk)
	}
	require.NoError(t, rows.Err())
	require.Len(t, tasks, 3)

	w := do(http.MethodGet, "/api/v1/reviews/assigned?page_size=50", "", bearer(tasks[0].reviewer))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var page oapi.ReviewTaskPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	found := false
	for _, it := range page.Items {
		if it.Id == tasks[0].id {
			found = true
			require.Equal(t, c, it.Claim.Id)
			require.Equal(t, oapi.ClaimSummaryVerdictState("in_review"), it.Claim.VerdictState)
			require.Equal(t, 2, it.EvidenceCount)
		}
	}
	require.True(t, found, "the task is listed for its reviewer")

	for _, tk := range tasks {
		w := do(http.MethodPost, "/api/v1/reviews/"+tk.id+"/vote", `{"decision":"refuted","reason":"两条官方辟谣相互印证，原说法不实"}`,
			bearer(tk.reviewer))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	require.Equal(t, "provisional", state(), "getClaim shows the verdict at once")

	// FR-RV-2 on the same wiring: a guest reads the closed panel with its three signed reasons.
	w = do(http.MethodGet, "/api/v1/claims/"+c+"/reviews", "", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var reviews oapi.ClaimReviews
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reviews))
	require.Len(t, reviews.Items, 1)
	require.Len(t, reviews.Items[0].Votes, 3)
	require.NotNil(t, reviews.Items[0].Result)
	require.Equal(t, oapi.ClaimReviewPanelResult("refuted"), *reviews.Items[0].Result)
	require.Equal(t, "两条官方辟谣相互印证，原说法不实", reviews.Items[0].Votes[0].Reason)
}

// TestFR_RV_3_NoAgreementProductionWiring_Integration (PRD FR-RV-3 「不满足时保持「尚无定论」」): on the production wiring,
// credible votes cast through castVote and one evidence item leave the claim at no_verdict; the second item opens
// the review; three reviewers who do not agree on a pole (supported, refuted, insufficient) send it back to
// no_verdict, and getClaim shows that to a guest at once, with a null verdict; more credible votes after that still
// make no verdict.
func TestFR_RV_3_NoAgreementProductionWiring_Integration(t *testing.T) {
	withEnv(t, nil)
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	ctx := context.Background()
	bearer := func(u string) string {
		pair, err := tok.Issue(u, "human", 0, time.Hour)
		require.NoError(t, err)
		return "Bearer " + pair.Access
	}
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
	for range 3 { // at least 3 eligible reviewers in the domain, whatever the shared database holds
		u := testenv.NewUser(t, pool, "human")
		_, err := pool.Exec(ctx, `UPDATE users SET is_reviewer = true WHERE id = $1`, u)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, 'health', 80)`, ids.NewULID(), u)
		require.NoError(t, err)
	}
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	claimOf := func() oapi.ClaimSummary {
		w := do(http.MethodGet, "/api/v1/claims/"+c, "", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return d.Claim
	}
	evidence := func(i int) {
		w := do(http.MethodPost, "/api/v1/claims/"+c+"/evidences",
			fmt.Sprintf(`{"stance":"support","body":"官方通报 %d","source_url":"https://www.nhc.gov.cn/n/%d"}`, i, i),
			bearer(testenv.NewUser(t, pool, "human")))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}

	credible := func(n int) { // n new users cast a credibility vote through castVote
		for range n {
			w := do(http.MethodPost, "/api/v1/claims/"+c+"/votes", `{"kind":"credibility","value":"credible"}`,
				bearer(testenv.NewUser(t, pool, "human")))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	}

	credible(5)
	evidence(0)
	got := claimOf()
	require.Equal(t, oapi.ClaimSummaryVerdictState("no_verdict"), got.VerdictState, "one evidence item: no review")
	require.Nil(t, got.Verdict)
	evidence(1)
	got = claimOf()
	require.Equal(t, oapi.ClaimSummaryVerdictState("in_review"), got.VerdictState)
	require.Nil(t, got.Verdict, "a review in progress has no verdict")

	rows, err := pool.Query(ctx, `SELECT v.reviewer_id, v.id FROM review_votes v JOIN review_panels p ON p.id = v.panel_id
		WHERE p.claim_id = $1 AND p.status = 'open' ORDER BY v.reviewer_id`, c)
	require.NoError(t, err)
	var tasks [][2]string
	for rows.Next() {
		var tk [2]string
		require.NoError(t, rows.Scan(&tk[0], &tk[1]))
		tasks = append(tasks, tk)
	}
	require.NoError(t, rows.Err())
	require.Len(t, tasks, 3)
	for i, d := range []string{"supported", "refuted", "insufficient"} {
		w := do(http.MethodPost, "/api/v1/reviews/"+tasks[i][1]+"/vote",
			fmt.Sprintf(`{"decision":%q,"reason":"两条来源说法不一，我的判断是 %s"}`, d, d), bearer(tasks[i][0]))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	got = claimOf()
	require.Equal(t, oapi.ClaimSummaryVerdictState("no_verdict"), got.VerdictState, "no two reviewers agree: 尚无定论")
	require.Nil(t, got.Verdict)

	credible(5) // after C3, more credible votes still make no verdict
	got = claimOf()
	require.Equal(t, oapi.ClaimSummaryVerdictState("no_verdict"), got.VerdictState, "community votes never decide")
	require.Nil(t, got.Verdict)
	var st string
	var verdict *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT verdict_state, verdict FROM claims WHERE id = $1`, c).Scan(&st, &verdict))
	require.Equal(t, "no_verdict", st)
	require.Nil(t, verdict)
}

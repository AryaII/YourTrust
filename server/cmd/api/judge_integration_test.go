//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

const judgeAIToken = "fr-pl-6-internal-token-at-least-32-bytes" // gitleaks:allow

// judgeAI is a fake ai-service: it answers with answer(candidate ids it was sent) and counts calls.
type judgeAI struct {
	mu     sync.Mutex
	sent   [][]string
	calls  atomic.Int32
	answer func(sent []string) string
}

func (a *judgeAI) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.calls.Add(1)
		if r.URL.Path != "/v1/judge-same-claim" || r.Header.Get("X-Internal-Token") != judgeAIToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Candidates []struct{ ID, Title string } `json:"candidates"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		var sent []string
		for _, c := range req.Candidates {
			sent = append(sent, c.ID)
		}
		a.mu.Lock()
		a.sent = append(a.sent, sent)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(a.answer(sent)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// judgeEngine is the production wiring with ai-service at url (YT_AI_SERVICE_URL) and the shared token.
func judgeEngine(t *testing.T, pool *pgxpool.Pool, url string) http.Handler {
	t.Helper()
	withEnv(t, map[string]string{"YT_AI_SERVICE_URL": url})
	rdb, n := testenv.Redis(t)
	return newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret, AIServiceToken: judgeAIToken}, pool, rdb, n, clock.Real{})
}

func postJudge(e http.Handler, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup/judge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.RemoteAddr = randomAddr() + ":5000"
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func judgeJSON(t *testing.T, idList ...string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"candidate_ids": idList, "title": "页面标题 " + ids.NewULID(), "snippet": "正文片段"})
	require.NoError(t, err)
	return string(b)
}

// TestFR_PL_6_ProductionWiring_Integration: on the production wiring (wire, judgeClient from YT_AI_SERVICE_URL and
// AI_SERVICE_TOKEN, claim.LookupReader over PostgreSQL, RequireActive from the users table) a logged-in user's
// judgement goes to ai-service with the first 3 ids minus the folded one, in the order sent; same naming a sent id
// comes back with that id and its verdict, and the body matches JudgeResponse of api/openapi.yaml. same naming the
// 4th id (not sent) is unavailable. Nothing is written: claim_sources and idempotency_keys stay untouched.
func TestFR_PL_6_ProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	l := newLookupEnv(t, pool)
	a, b, d := l.claim("判断候选甲 "+ids.NewULID(), 1, false), l.claim("判断候选乙 "+ids.NewULID(), 1, false), l.claim("判断候选丁 "+ids.NewULID(), 1, false)
	c := l.claim("判断候选丙 "+ids.NewULID(), 1, true)
	same := b
	ai := &judgeAI{answer: func([]string) string {
		return `{"result":"ok","verdict":"same","same_claim_id":"` + same + `","reason":"讨论同一断言","model":"fake","tokens_in":5,"tokens_out":1}`
	}}
	e := judgeEngine(t, pool, ai.start(t).URL)
	ctx := context.Background()
	user := testenv.NewUser(t, pool, "human")
	tok := accessToken(t, clock.Real{}, user)
	contract := loadContract(t)

	w := postJudge(e, tok, judgeJSON(t, a, c, b, d))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var v any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	require.NoError(t, contract.doc.Components.Schemas["JudgeResponse"].Value.VisitJSON(v), w.Body.String())
	require.JSONEq(t, `{"result":"ok","verdict":"same","same_claim_id":"`+b+`","reason":"讨论同一断言"}`, w.Body.String())
	require.Equal(t, [][]string{{a, b}}, ai.sent, "the first 3 minus the folded one, in the order sent; d is 4th")

	same = d
	w = postJudge(e, tok, judgeJSON(t, a, c, b, d))
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"result":"unavailable","same_claim_id":null,"reason":null}`, w.Body.String())

	var written int
	require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM claim_sources WHERE bound_by = $1) + (SELECT count(*) FROM idempotency_keys WHERE user_id = $1)`, user).Scan(&written))
	require.Zero(t, written, "advice only: nothing is bound or stored")

	// a guest gets the login prompt and ai-service is not called
	before := ai.calls.Load()
	w = postJudge(e, "", judgeJSON(t, a))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Body.String(), "LOGIN_REQUIRED")
	require.Equal(t, before, ai.calls.Load())
}

// TestFR_PL_6_E15_AIServiceDown_Integration: ai-service unreachable, or not configured (no YT_AI_SERVICE_URL) → 200
// result=unavailable on the production wiring (the button shows 暂不可用); lookupClaims and the binding are separate
// routes and keep working.
func TestFR_PL_6_E15_AIServiceDown_Integration(t *testing.T) {
	pool := testenv.PG(t)
	l := newLookupEnv(t, pool)
	a := l.claim("判断候选 "+ids.NewULID(), 1, false)
	tok := accessToken(t, clock.Real{}, testenv.NewUser(t, pool, "human"))
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	for name, url := range map[string]string{"unreachable": dead.URL, "not configured": ""} {
		t.Run(name, func(t *testing.T) {
			e := judgeEngine(t, pool, url)
			w := postJudge(e, tok, judgeJSON(t, a))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.JSONEq(t, `{"result":"unavailable","same_claim_id":null,"reason":null}`, w.Body.String())
		})
	}
}

// TestFR_PL_6_PoolOfTwo_Integration: AGENTS.md §8: with a pool of 2 connections, 12 concurrent judgements all answer
// 200 (the handler holds no transaction and no connection while it waits for ai-service).
func TestFR_PL_6_PoolOfTwo_Integration(t *testing.T) {
	_ = testenv.PG(t) // skip without YT_TEST_PG_DSN; one-time migration
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	l := newLookupEnv(t, pool)
	a, b := l.claim("并发判断甲 "+ids.NewULID(), 1, false), l.claim("并发判断乙 "+ids.NewULID(), 1, false)
	ai := &judgeAI{answer: func([]string) string { return `{"result":"ok","verdict":"unsure","same_claim_id":null,"reason":null}` }}
	e := judgeEngine(t, pool, ai.start(t).URL)
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		tok := accessToken(t, clock.Real{}, testenv.NewUser(t, pool, "human"))
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := postJudge(e, tok, judgeJSON(t, a, b))
			codes[i] = w.Code
		}()
	}
	wg.Wait()
	for i, c := range codes {
		require.Equal(t, http.StatusOK, c, "request %d", i)
	}
	require.EqualValues(t, 12, ai.calls.Load())
}

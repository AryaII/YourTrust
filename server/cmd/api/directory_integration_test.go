//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

type dirHarness struct {
	t    *testing.T
	pool *pgxpool.Pool
	clk  *clock.Fake
	e    *gin.Engine
}

// newDirHarness mounts the bounty module with the production sqlDirectory on a pool of maxConns connections.
func newDirHarness(t *testing.T, maxConns int32) *dirHarness {
	t.Helper()
	testenv.PG(t) // skips without YT_TEST_PG_DSN, migrates up once
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{bounty.Module(bounty.Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log, Directory: sqlDirectory{},
	})})
	return &dirHarness{t: t, pool: pool, clk: clk, e: e}
}

func (h *dirHarness) fundedUser(points int64) string {
	u := testenv.NewUser(h.t, h.pool, "human")
	p := ledger.NewPoster(h.clk, outbox.ProducerServer)
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := p.Post(context.Background(), tx, ledger.TopupPosting(ids.NewULID(), u, points))
		return err
	}))
	return u
}

func (h *dirHarness) publish(user, claim string) *httptest.ResponseRecorder {
	raw, err := json.Marshal(map[string]any{
		"claim_id": claim, "reward": 10, "mode": "human", "acceptance_criteria": "需要提供原始出处链接和截图",
		"deadline": h.clk.Now().Add(48 * time.Hour).Format(time.RFC3339),
	})
	require.NoError(h.t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bounties", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+user)
	req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

// The production adapter against the real claims and users tables: title, domain, nickname, folded, unknown.
func TestFR_BT_1_SQLDirectory_Integration(t *testing.T) {
	h := newDirHarness(t, 4)
	poster := h.fundedUser(1000)
	c := testenv.NewClaim(t, h.pool, poster, false)
	var nick string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT nickname FROM users WHERE id=$1`, poster).Scan(&nick))

	w := h.publish(poster, c.ID)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
	assert.Equal(t, oapi.ClaimRef{Id: c.ID, Title: c.Title, Domain: oapi.Domain(c.Domain)}, d.Bounty.Claim)
	assert.Equal(t, nick, d.Bounty.Poster.Nickname)

	folded := testenv.NewClaim(t, h.pool, poster, true)
	w = h.publish(poster, folded.ID)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), string(oapi.CLAIMFOLDED))

	w = h.publish(poster, ids.NewULID())
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"claim_id"`)
}

// The directory reads run on the publish transaction: with a pool of 2 connections, 12 concurrent publishes (8
// posters, one of them 5 times) all finish. A second pool connection per request would exhaust the pool and hang.
func TestFR_BT_1_SQLDirectoryPoolBound_Integration(t *testing.T) {
	h := newDirHarness(t, 2)
	setup := testenv.NewUser(t, h.pool, "human")
	claim := testenv.NewClaim(t, h.pool, setup, false).ID
	posters := make([]string, 0, 12)
	busy := h.fundedUser(1000)
	for i := 0; i < 7; i++ {
		posters = append(posters, h.fundedUser(1000))
	}
	for i := 0; i < 5; i++ {
		posters = append(posters, busy)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, p := range posters {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			w := h.publish(p, claim)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(p)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("publishes did not finish within 30 s: pool exhausted")
	}
	assert.Equal(t, map[int]int{http.StatusCreated: 12}, codes)
}

func (h *dirHarness) take(user, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bounties/"+id+"/take", nil)
	req.Header.Set("Authorization", "Bearer "+user)
	req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

// openBounty publishes a reward-100 bounty (default threshold 20) on a new claim in domain "health".
func (h *dirHarness) openBounty() string {
	poster := h.fundedUser(1000)
	raw, err := json.Marshal(map[string]any{
		"claim_id": testenv.NewClaim(h.t, h.pool, poster, false).ID, "reward": 100, "mode": "human",
		"acceptance_criteria": "需要提供原始出处链接和截图", "deadline": h.clk.Now().Add(48 * time.Hour).Format(time.RFC3339),
	})
	require.NoError(h.t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bounties", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+poster)
	req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &d))
	return d.Bounty.Id
}

// setRep writes a user_domain_reputation row (module B's table; the test only needs the row).
func (h *dirHarness) setRep(user, domain string, score int) {
	_, err := h.pool.Exec(context.Background(), `INSERT INTO user_domain_reputation (id, user_id, domain, score)
		VALUES ($1, $2, $3::yt_domain, $4) ON CONFLICT (user_id, domain) DO UPDATE SET score = EXCLUDED.score`,
		ids.NewULID(), user, domain, score)
	require.NoError(h.t, err)
}

// The production adapter's Taker against the real users and user_domain_reputation tables: no row → 0, only the
// claim's domain counts, kind=ai is read from users.
func TestFR_BT_3_SQLDirectoryTaker_Integration(t *testing.T) {
	h := newDirHarness(t, 4)
	id := h.openBounty()

	taker := testenv.NewUser(t, h.pool, "human")
	w := h.take(taker, id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"current":0`)

	h.setRep(taker, "technology", 90)
	h.setRep(taker, "health", 19)
	w = h.take(taker, id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), string(oapi.REPUTATIONTOOLOW))
	assert.Contains(t, w.Body.String(), `"current":19`)

	ai := testenv.NewUser(t, h.pool, "ai")
	h.setRep(ai, "health", 50)
	w = h.take(ai, id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), string(oapi.FORBIDDEN), "kind=ai cannot take a mode=human bounty")

	h.setRep(taker, "health", 20)
	w = h.take(taker, id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var tx pgx.Tx
	tx, err := h.pool.Begin(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	ti, err := sqlDirectory{}.Taker(context.Background(), tx, ai, "health")
	require.NoError(t, err)
	assert.Equal(t, bounty.TakerInfo{Kind: "ai", Reputation: 50}, ti)
}

// The Taker read runs on the take transaction: with a pool of 2 connections, 12 concurrent takes on 12 bounties all
// finish (AGENTS.md §8).
func TestFR_BT_3_SQLDirectoryTakePoolBound_Integration(t *testing.T) {
	h := newDirHarness(t, 2)
	type job struct{ taker, id string }
	var jobs []job
	for i := 0; i < 12; i++ {
		u := testenv.NewUser(t, h.pool, "human")
		h.setRep(u, "health", 20)
		jobs = append(jobs, job{u, h.openBounty()})
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			w := h.take(j.taker, j.id)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(j)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("takes did not finish within 30 s: pool exhausted")
	}
	assert.Equal(t, map[int]int{http.StatusOK: 12}, codes)
}

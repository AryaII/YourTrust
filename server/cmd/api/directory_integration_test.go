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
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Verifier: authtest.Verifier{}, Log: log, Directory: sqlDirectory{},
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

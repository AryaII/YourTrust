//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_6_EvidenceTipsTotal_Integration (CI-A-016 (3)): on the production wiring, two tips (3 and 4 points) on
// one evidence item and none on another of the same claim; listEvidences answers tips_total 7 and 0, and the body
// matches the contract. With a pool of 2 connections, 12 guests list the evidence at once and all finish (the tip
// totals are read on the list's transaction, never on a second pool connection, AGENTS.md §8).
func TestFR_CL_6_EvidenceTipsTotal_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pcfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := loadContract(t)

	author := testenv.NewUser(t, pool, "human")
	tipped := testenv.NewEvidence(t, pool, author)
	var claimID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT claim_id FROM evidences WHERE id = $1`, tipped).Scan(&claimID))
	untipped := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url)
		VALUES ($1, $2, $3, 'refute', '另一条证据', 'https://example.org/e/other')`, untipped, claimID, author)
	require.NoError(t, err)

	tipper := testenv.NewUser(t, pool, "human")
	p := ledger.NewPoster(clk, outbox.ProducerServer)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), tipper, 100))
		return err
	}))
	pair, err := tok.Issue(tipper, "human", 0, time.Hour)
	require.NoError(t, err)
	for _, amount := range []string{"3", "4"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evidences/"+tipped+"/tips",
			strings.NewReader(`{"amount":`+amount+`}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", "Bearer "+pair.Access)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}

	list := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/claims/"+claimID+"/evidences", nil))
		return w
	}
	w := list()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var raw any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	op := c.ids["listEvidences"]
	schema := op.Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	require.NoError(t, schema.VisitJSON(raw), "200 body matches the contract")
	var page struct {
		Items []struct {
			ID        string `json:"id"`
			TipsTotal int64  `json:"tips_total"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	got := map[string]int64{}
	for _, it := range page.Items {
		got[it.ID] = it.TipsTotal
	}
	require.Equal(t, map[string]int64{tipped: 7, untipped: 0}, got)

	res := make([]*httptest.ResponseRecorder, 12)
	var wg sync.WaitGroup
	for i := range res {
		wg.Add(1)
		go func(i int) { defer wg.Done(); res[i] = list() }(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("listEvidences did not finish within 30 s: pool exhausted")
	}
	for _, w := range res {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"tips_total":7`)
	}
}

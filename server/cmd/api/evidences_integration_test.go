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

// TestFR_CL_6_TipProductionWiring_Integration: tipEvidence on the production wiring (wire, sqlEvidences on the real
// evidences table, real JWTs, RequireActive from the database) with a pool of 2 connections: 12 tippers tip one
// evidence at once and all succeed (the author lookup runs on the request's transaction; a second pool connection
// per request would exhaust the pool and hang). The 201 body matches TipResult; the 403 (own evidence), 404 (unknown
// evidence) and 409 (balance) bodies match Error, and the contract declares each status.
func TestFR_CL_6_TipProductionWiring_Integration(t *testing.T) {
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
	op := c.ids["tipEvidence"]
	route := mountedRoute{Method: http.MethodPost, Path: "/api/v1/evidences/:evidence_id/tips", Op: op}

	funded := func(points int64) (string, string) {
		u := testenv.NewUser(t, pool, "human")
		if points > 0 {
			p := ledger.NewPoster(clk, outbox.ProducerServer)
			require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
				_, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), u, points))
				return err
			}))
		}
		pair, err := tok.Issue(u, "human", 0, time.Hour)
		require.NoError(t, err)
		return u, "Bearer " + pair.Access
	}
	tip := func(authz, evidence, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evidences/"+evidence+"/tips", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", authz)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	balance := func(u string) int64 {
		var b int64
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(SUM(balance),0) FROM ledger_accounts
			WHERE owner_type='user' AND owner_id=$1 AND kind='available'`, u).Scan(&b))
		return b
	}

	author, authorAuth := funded(0)
	ev := testenv.NewEvidence(t, pool, author)

	tippers := make([]string, 12)
	auths := make([]string, 12)
	for i := range tippers {
		tippers[i], auths[i] = funded(100)
	}
	res := make([]*httptest.ResponseRecorder, 12)
	var wg sync.WaitGroup
	for i := range auths {
		wg.Add(1)
		go func(i int) { defer wg.Done(); res[i] = tip(auths[i], ev, `{"amount":5}`) }(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("tips did not finish within 30 s: pool exhausted")
	}
	schema := c.doc.Components.Schemas["TipResult"].Value
	for i, w := range res {
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.NotNil(t, op.Op.Responses.Status(w.Code))
		var v any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		require.NoError(t, schema.VisitJSON(v), "201 body matches TipResult")
		require.EqualValues(t, 95, v.(map[string]any)["available_after"])
		require.EqualValues(t, 95, balance(tippers[i]))
	}
	require.EqualValues(t, 60, balance(author))

	w := tip(authorAuth, ev, `{"amount":1}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	checkErrorBody(t, c, route, w)
	w = tip(auths[0], ids.NewULID(), `{"amount":1}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	checkErrorBody(t, c, route, w)
	w = tip(auths[0], ev, `{"amount":96}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"INSUFFICIENT_BALANCE"`)
	checkErrorBody(t, c, route, w)
	w = tip(auths[0], ev, `{"amount":0}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	checkErrorBody(t, c, route, w)
}

// TestFR_CL_6_SQLEvidences_Integration: the production adapter returns the author of an evidence and
// ledger.ErrEvidenceNotFound for an unknown id.
func TestFR_CL_6_SQLEvidences_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	author := testenv.NewUser(t, pool, "human")
	ev := testenv.NewEvidence(t, pool, author)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		got, err := sqlEvidences{}.Author(ctx, tx, ev)
		require.NoError(t, err)
		require.Equal(t, author, got)
		_, err = sqlEvidences{}.Author(ctx, tx, ids.NewULID())
		require.ErrorIs(t, err, ledger.ErrEvidenceNotFound)
		return nil
	}))
}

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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_6_TipProductionWiring_Integration: tipEvidence on the production wiring (wire, adapters.Evidences on the
// real evidences, claims and users tables, real JWTs, RequireActive from the database) with a pool of 2 connections:
// 12 tippers tip one evidence at once and all succeed (the evidence lookup runs on the request's transaction and its
// FOR SHARE locks do not block each other; a second pool connection per request would exhaust the pool and hang). The
// 201 body matches TipResult; the 403 (own evidence; author_not_tippable), 404 (unknown evidence) and 409 (balance;
// CLAIM_FOLDED) bodies match Error, and the contract declares each status.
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

	// The refusals of CI-A-016 (4) on the production adapter: the 409 and the 403 bodies match Error.
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = (SELECT claim_id FROM evidences WHERE id = $1)`, ev)
	require.NoError(t, err)
	w = tip(auths[0], ev, `{"amount":1}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"CLAIM_FOLDED"`)
	checkErrorBody(t, c, route, w)
	w = tip(auths[0], testenv.NewEvidence(t, pool, testenv.NewUser(t, pool, "ai")), `{"amount":1}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"author_not_tippable"`)
	checkErrorBody(t, c, route, w)
	require.EqualValues(t, 95, balance(tippers[0]))
}

// TestFR_CL_6_AdapterEvidencesLocks_Integration: the production adapter's ForTip keeps the claim, the evidence and the
// author locked until the transaction ends: a fold of either and a ban of the author fail with 55P03 under a 200 ms
// lock_timeout while it is open, and go through after it ends. (Without the FOR SHARE locks a fold could commit
// between the refusal check and the posting.) Another ForTip on the same evidence is not blocked.
func TestFR_CL_6_AdapterEvidencesLocks_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	author := testenv.NewUser(t, pool, "human")
	ev := testenv.NewEvidence(t, pool, author)
	writes := []string{
		`UPDATE claims SET status = 'folded' WHERE id = (SELECT claim_id FROM evidences WHERE id = $1)`,
		`UPDATE evidences SET status = 'folded' WHERE id = $1`,
		`UPDATE users SET status = 'banned' WHERE id = (SELECT author_id FROM evidences WHERE id = $1)`,
	}
	try := func(sql string) error {
		return db.InTx(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '200ms'`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, sql, ev)
			return err
		})
	}
	a := adapters.Evidences{}
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = a.ForTip(ctx, tx, ev)
	require.NoError(t, err)
	require.NoError(t, db.InTx(ctx, pool, func(tx2 pgx.Tx) error { // a concurrent tip's read is not blocked
		if _, err := tx2.Exec(ctx, `SET LOCAL lock_timeout = '200ms'`); err != nil {
			return err
		}
		_, err := a.ForTip(ctx, tx2, ev)
		return err
	}))
	for _, sql := range writes {
		var pgErr *pgconn.PgError
		require.ErrorAs(t, try(sql), &pgErr, sql)
		require.Equal(t, "55P03", pgErr.Code, sql)
	}
	require.NoError(t, tx.Rollback(ctx))
	for _, sql := range writes {
		require.NoError(t, try(sql), sql)
	}
}

// TestFR_CL_6_AdapterEvidences_Integration: the production adapter (cmd/internal/adapters.Evidences) reads the
// author and the four refusal facts of an evidence, answers ledger.ErrEvidenceNotFound for an unknown id, and maps
// evidence ids to authors for the reconciliation (an unknown id is absent).
func TestFR_CL_6_AdapterEvidences_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	author, ai := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "ai")
	ev, folded, aiEv := testenv.NewEvidence(t, pool, author), testenv.NewEvidence(t, pool, author), testenv.NewEvidence(t, pool, ai)
	_, err := pool.Exec(ctx, `UPDATE evidences SET status = 'folded' WHERE id = $1`, folded)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = (SELECT claim_id FROM evidences WHERE id = $1)`, folded)
	require.NoError(t, err)
	a := adapters.Evidences{}
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		got, err := a.ForTip(ctx, tx, ev)
		require.NoError(t, err)
		require.Equal(t, ledger.EvidenceFacts{AuthorID: author}, got)
		got, err = a.ForTip(ctx, tx, folded)
		require.NoError(t, err)
		require.Equal(t, ledger.EvidenceFacts{AuthorID: author, EvidenceFolded: true, ClaimFolded: true}, got)
		got, err = a.ForTip(ctx, tx, aiEv)
		require.NoError(t, err)
		require.Equal(t, ledger.EvidenceFacts{AuthorID: ai, AuthorAI: true}, got)
		_, err = a.ForTip(ctx, tx, ids.NewULID())
		require.ErrorIs(t, err, ledger.ErrEvidenceNotFound)

		unknown := ids.NewULID()
		m, err := a.Authors(ctx, tx, []string{ev, aiEv, unknown})
		require.NoError(t, err)
		require.Equal(t, map[string]string{ev: author, aiEv: ai}, m)
		m, err = a.Authors(ctx, tx, nil)
		require.NoError(t, err)
		require.Empty(t, m)
		return nil
	}))
	_, err = pool.Exec(ctx, `UPDATE users SET status = 'banned' WHERE id = $1`, author)
	require.NoError(t, err)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		got, err := a.ForTip(ctx, tx, ev)
		require.NoError(t, err)
		require.Equal(t, ledger.EvidenceFacts{AuthorID: author, AuthorBanned: true}, got)
		return nil
	}))
}

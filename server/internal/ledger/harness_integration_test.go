//go:build integration

package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

var testGatewaySecret = []byte("integration-test-gateway-secret-0001")

type harness struct {
	t    *testing.T
	pool *pgxpool.Pool
	clk  *clock.Fake
	svc  *Service
	e    *gin.Engine
	deps Deps // as mounted on e (mock payment page on, as in dev)
}

func newHarness(t *testing.T) *harness { return buildHarness(t, true, 0) }

// newHarnessWithoutRedis proves that correctness never depends on Redis (AGENTS.md §8).
func newHarnessWithoutRedis(t *testing.T) *harness { return buildHarness(t, false, 0) }

// newHarnessMaxConns mounts the module on its own pool of maxConns connections (pool exhaustion tests).
func newHarnessMaxConns(t *testing.T, maxConns int32) *harness {
	return buildHarness(t, true, maxConns)
}

// buildHarness uses the shared test pool, or a separate pool of maxConns connections when maxConns > 0.
func buildHarness(t *testing.T, withRedis bool, maxConns int32) *harness {
	t.Helper()
	pool := testenv.PG(t) // skips without YT_TEST_PG_DSN, migrates up once
	if maxConns > 0 {
		cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
	}
	rdb, n := testenv.Redis(t)
	if !withRedis {
		rdb = nil
	}
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	log := logging.NewTo(io.Discard, "api-server", "error")
	d := Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
		GatewaySecret: testGatewaySecret, PayURL: "/mock-gateway/topup", MockGateway: true, Evidences: testEvidences{},
	}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(d)})
	return &harness{t: t, pool: pool, clk: clk, svc: NewService(d), e: e, deps: d}
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

// do sends a request; user "" means no Authorization header, key "" means no Idempotency-Key.
func (h *harness) do(method, path, user, key string, body any) *httptest.ResponseRecorder {
	return h.doCtx(context.Background(), method, path, user, key, body)
}

// doCtx is do with a request context (a deadline lets a starved request fail instead of hanging the test).
func (h *harness) doCtx(ctx context.Context, method, path, user, key string, body any) *httptest.ResponseRecorder {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewBufferString(b)
	default:
		raw, err := json.Marshal(b)
		require.NoError(h.t, err)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[map[string]any](t, w)["code"].(string)
}

func newKey() string { return "k-" + ids.NewULID() }

func (h *harness) createTopup(user string, cny int) string {
	w := h.do(http.MethodPost, "/api/v1/topup", user, newKey(), map[string]any{"amount_cny": cny})
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return decode[map[string]any](h.t, w)["id"].(string)
}

func (h *harness) callback(order, ref string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/topup/"+order+"/callback", "", "", map[string]any{
		"gateway_ref": ref, "status": "success", "signature": Signature(testGatewaySecret, order, ref, "success"),
	})
}

// fund gives user `cny` yuan of points through the real top-up path.
func (h *harness) fund(user string, cny int) {
	o := h.createTopup(user, cny)
	w := h.callback(o, "g-"+o)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
}

func (h *harness) balance(user string, kind AccountKind) int64 {
	var b int64
	err := h.pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(balance),0) FROM ledger_accounts WHERE owner_type='user' AND owner_id=$1 AND kind=$2`, user, string(kind)).Scan(&b)
	require.NoError(h.t, err)
	return b
}

func (h *harness) count(sql string, args ...any) int64 {
	var n int64
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

// requireLedgerInvariants checks docs/state-machines.md §7 over the whole database: Σ balances = 0, every txn
// balanced, no negative user account, and every cached balance equals Σcredits − Σdebits of its entries.
func requireLedgerInvariants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var sum int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(SUM(balance),0) FROM ledger_accounts`).Scan(&sum))
	require.Zero(t, sum, "Σ over all accounts must be 0")
	var n int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT txn_id FROM ledger_entries GROUP BY txn_id
		HAVING SUM(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0) x`).Scan(&n))
	require.Zero(t, n, "every txn_id: debits = credits")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ledger_accounts WHERE owner_type='user' AND balance < 0`).Scan(&n))
	require.Zero(t, n, "no negative user balance")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ledger_accounts a LEFT JOIN (
		SELECT account_id, SUM(CASE direction WHEN 'credit' THEN amount ELSE -amount END) s FROM ledger_entries GROUP BY account_id
		) e ON e.account_id = a.id WHERE a.balance <> COALESCE(e.s, 0)`).Scan(&n))
	require.Zero(t, n, "balance = Σcredits − Σdebits for every account")
}

// outboxEnvelope returns the payload column of the newest outbox row of eventType for aggregate id.
func (h *harness) outboxEnvelope(eventType, aggregateID string) outbox.Envelope {
	var raw []byte
	err := h.pool.QueryRow(context.Background(), `SELECT payload FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2
		ORDER BY created_at DESC LIMIT 1`, eventType, aggregateID).Scan(&raw)
	require.NoError(h.t, err)
	var env outbox.Envelope
	require.NoError(h.t, json.Unmarshal(raw, &env))
	return env
}

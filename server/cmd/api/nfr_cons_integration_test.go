//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// NFR-CONS (PRD 9 一致性), part (a) as the owner scoped it on 2026-12-22: points are strongly consistent, every call
// can be replayed, and a reconciliation finds zero difference. Part (b), hot list and stats eventually consistent
// within 5 s, belongs to module B (docs/contract-issues.md CI-A-008).
//
// The suite lives in cmd/api because it crosses modules: the ledger module (top-up, callback, close scan) and the
// bounty module (with the production sqlDirectory) are mounted on one engine, one pool and one fake clock.
//
// The reconciliation rebuilds every user's balances from the business tables alone (paid topup_orders, bounties and
// their statuses) and compares them with the ledger; it also checks, per bounty, which postings exist for its status,
// that the 1-point fee is never returned, and, per top-up order, that only a paid order has exactly one credit. It
// covers the M1 postings (P-TOPUP, P-PUBLISH, P-SETTLE, P-REFUND, P-RELEASE); a bounty whose hold went to arbitration
// (P-MEDIATE, P-COMPENSATE, M7) is reported as out of scope rather than guessed at.

const consGatewaySecret = "nfr-cons-test-gateway-secret" // gitleaks:allow

// consCall is one recorded user intent: what was sent and the answer the replay phase must get again.
type consCall struct {
	name, path, user, key, body string // key "" = top-up callback (idempotent on the order id, no header)
	code                        int
	resp                        string // normalised body (norm)
}

type consHarness struct {
	t         *testing.T
	pool      *pgxpool.Pool
	clk       *clock.Fake
	e         *gin.Engine
	bountySvc *bounty.Service // same deps as the mounted module: drives B9 as the M3 consumer will
	ledgerSvc *ledger.Service
	mu        sync.Mutex
	calls     []*consCall
}

// newConsHarness mounts the bounty module (production sqlDirectory) and the ledger module on one engine, a pool of
// maxConns connections and one fake clock, as wire mounts them; tokens are user ids (authtest).
func newConsHarness(t *testing.T, maxConns int32) *consHarness {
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
	gates := authtest.Gates(&authtest.Accounts{})
	bd := bounty.Deps{Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: gates, Log: log, Directory: sqlDirectory{},
		Materials: bountyMaterials{fakeClaimMaterials{}}}
	ld := ledger.Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: gates, Log: log,
		GatewaySecret: []byte(consGatewaySecret), PayURL: "http://gateway.invalid/pay",
	}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{bounty.Module(bd), ledger.Module(ld)})
	return &consHarness{t: t, pool: pool, clk: clk, e: e, bountySvc: bounty.NewService(bd), ledgerSvc: ledger.NewService(ld)}
}

func (c *consHarness) user() string { return testenv.NewUser(c.t, c.pool, "human") }

// taker is a human with reputation 100 in health, the domain of testenv claims (above every reward tier).
func (c *consHarness) taker() string {
	u := c.user()
	_, err := c.pool.Exec(context.Background(), `INSERT INTO user_domain_reputation (id, user_id, domain, score)
		VALUES ($1, $2, 'health'::yt_domain, 100)`, ids.NewULID(), u)
	require.NoError(c.t, err)
	return u
}

// post sends one request; goroutine-safe (no require). user "" sends no Authorization, key "" no Idempotency-Key.
func (c *consHarness) post(ctx context.Context, path, user, key, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = bytes.NewBufferString(body)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	c.e.ServeHTTP(w, req)
	return w
}

func (c *consHarness) count(sql string, args ...any) int64 {
	c.t.Helper()
	var n int64
	require.NoError(c.t, c.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

func (c *consHarness) str(sql string, args ...any) string {
	c.t.Helper()
	var s string
	require.NoError(c.t, c.pool.QueryRow(context.Background(), sql, args...).Scan(&s))
	return s
}

// errCodeOf is the error code of a refusal, "" for a body without one.
func errCodeOf(body string) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	return e.Code
}

// norm drops request_id (new on every request, docs/conventions.md §12 (2)) and re-marshals with sorted keys.
func norm(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "<not JSON> " + string(raw)
	}
	if m, ok := v.(map[string]any); ok {
		delete(m, "request_id")
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "<not marshalable> " + string(raw)
	}
	return string(out)
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err) // only fixed test literals are marshalled
	}
	return string(raw)
}

func (c *consHarness) record(call *consCall) {
	c.mu.Lock()
	c.calls = append(c.calls, call)
	c.mu.Unlock()
}

// twice sends one user intent as two identical requests at the same instant under one Idempotency-Key (a double click,
// a client retry) and records it for the replay phase. Both copies must give the same answer, or one is refused with
// 409 REQUEST_IN_PROGRESS by the Redis in-flight mark while the other runs. Goroutine-safe: returns an error instead of
// failing the test.
func (c *consHarness) twice(ctx context.Context, name, path, user, body string) (*consCall, error) {
	key := "k-" + ids.NewULID()
	var ws [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range ws {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ws[i] = c.post(ctx, path, user, key, body)
		}(i)
	}
	wg.Wait()
	var answered []*httptest.ResponseRecorder
	for _, w := range ws {
		if !(w.Code == http.StatusConflict && errCodeOf(w.Body.String()) == string(oapi.REQUESTINPROGRESS)) {
			answered = append(answered, w)
		}
	}
	if len(answered) == 0 {
		return nil, fmt.Errorf("%s: both copies refused as in flight", name)
	}
	first := answered[0]
	for _, w := range answered[1:] {
		if w.Code != first.Code || norm(w.Body.Bytes()) != norm(first.Body.Bytes()) {
			return nil, fmt.Errorf("%s: one key, two answers: %d %s / %d %s", name, first.Code, first.Body, w.Code, w.Body)
		}
	}
	call := &consCall{name: name, path: path, user: user, key: key, body: body, code: first.Code, resp: norm(first.Body.Bytes())}
	c.record(call)
	return call, nil
}

func callbackBody(order, ref string) string {
	return mustJSON(map[string]string{
		"gateway_ref": ref, "status": string(oapi.Success),
		"signature": ledger.Signature([]byte(consGatewaySecret), order, ref, string(oapi.Success)),
	})
}

// callbacks delivers the gateway callback of order three times at once: twice with one gateway_ref (a retried
// delivery) and once with another (a second notification of the same payment). All three must answer the same: the
// first result (E43). Both distinct bodies are recorded for the replay phase.
func (c *consHarness) callbacks(ctx context.Context, order string) (*consCall, error) {
	path := "/api/v1/topup/" + order + "/callback"
	bodies := []string{callbackBody(order, "g-"+order), callbackBody(order, "g-"+order), callbackBody(order, "g-other-"+order)}
	ws := make([]*httptest.ResponseRecorder, len(bodies))
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ws[i] = c.post(ctx, path, "", "", bodies[i])
		}(i)
	}
	wg.Wait()
	for _, w := range ws[1:] {
		if w.Code != ws[0].Code || norm(w.Body.Bytes()) != norm(ws[0].Body.Bytes()) {
			return nil, fmt.Errorf("callback %s: different answers: %d %s / %d %s", order, ws[0].Code, ws[0].Body, w.Code, w.Body)
		}
	}
	var first *consCall
	for _, i := range []int{0, 2} {
		call := &consCall{name: "callback", path: path, body: bodies[i], code: ws[i].Code, resp: norm(ws[i].Body.Bytes())}
		c.record(call)
		if first == nil {
			first = call
		}
	}
	return first, nil
}

// topup creates an order of cny yuan (twice under one key) and returns its id.
func (c *consHarness) topup(ctx context.Context, user string, cny int) (string, error) {
	call, err := c.twice(ctx, "createTopup", "/api/v1/topup", user, fmt.Sprintf(`{"amount_cny":%d}`, cny))
	if err != nil {
		return "", err
	}
	if call.code != http.StatusCreated {
		return "", fmt.Errorf("createTopup: %d %s", call.code, call.resp)
	}
	var o oapi.TopupOrder
	if err := json.Unmarshal([]byte(call.resp), &o); err != nil {
		return "", err
	}
	return o.Id, nil
}

// consPath is one way a bounty goes in M1. Steps after publish: cancel, take, submit, b9 (precheck passed, driven by
// the domain function until FR-BT-5), accept, reject, accept-result. short: deadline 25 h after publish, so the
// deadline scan ends it; otherwise 20 days, which the test never reaches.
type consPath struct {
	name  string
	short bool
	steps []string
	final bounty.Status
}

var consPaths = []consPath{
	{"B4 cancel", false, []string{"cancel"}, bounty.StatusCancelled},
	{"stays open", false, nil, bounty.StatusOpen},
	{"B3 deadline scan", true, nil, bounty.StatusRefunded},
	{"stays in_progress", false, []string{"take"}, bounty.StatusInProgress},
	{"B6 deadline scan", true, []string{"take"}, bounty.StatusRefunded},
	{"stays ai_precheck", false, []string{"take", "submit"}, bounty.StatusAIPrecheck},
	{"B10 accept", false, []string{"take", "submit", "b9", "accept"}, bounty.StatusCompleted},
	{"B10 auto-accept scan", false, []string{"take", "submit", "b9"}, bounty.StatusCompleted},
	{"B12 accept the rejection", false, []string{"take", "submit", "b9", "reject", "accept-result"}, bounty.StatusRefunded},
	{"B12 no-reply scan", false, []string{"take", "submit", "b9", "reject"}, bounty.StatusRefunded},
}

func (p consPath) takes() bool {
	for _, s := range p.steps {
		if s == "take" {
			return true
		}
	}
	return false
}

func pathNamed(name string) consPath {
	for _, p := range consPaths {
		if p.name == name {
			return p
		}
	}
	panic("no path " + name)
}

// Rewards chosen so floor(reward×20/100) truncates in most of them, with the hold each must freeze written out by
// hand (docs/state-machines.md §7, conventions §3: floor), so the model does not reuse ledger.CompensationHold.
var consRewards = []int64{10, 17, 33, 99, 101, 250, 12, 55, 77, 13}

var consHolds = map[int64]int64{10: 2, 17: 3, 33: 6, 99: 19, 101: 20, 250: 50, 12: 2, 55: 11, 77: 15, 13: 2}

func consHold(reward int64) int64 {
	h, ok := consHolds[reward]
	if !ok {
		panic(fmt.Sprintf("no expected hold for reward %d", reward))
	}
	return h
}

var (
	consSubmission = mustJSON(map[string]any{
		"evidence": []any{
			map[string]any{"stance": "refute", "body": "原始报道写的是 2019 年", "source_url": "https://example.com/news/1"},
			map[string]any{"stance": "support", "body": "官方公告截图", "material_keys": []string{"u/01ABC/notice.png"}},
		},
		"note": "两条证据互相印证",
	})
	consReject = mustJSON(map[string]any{"reason": "证据与验收标准不符，缺少原始出处链接"})
)

type consBounty struct {
	poster, taker, claim string
	path                 consPath
	reward               int64
	id                   string
}

// chain runs one bounty's path at the harness clock; every HTTP step is sent twice under one key. B9 is applied twice
// at once, as a redelivered ai.precheck.completed would be: exactly one applies, the other is refused with 409.
func (c *consHarness) chain(ctx context.Context, b *consBounty, tm bounty.Timing) error {
	deadline := c.clk.Now().Add(20 * 24 * time.Hour)
	if b.path.short {
		deadline = c.clk.Now().Add(25 * time.Hour)
	}
	call, err := c.twice(ctx, "publish", "/api/v1/bounties", b.poster, mustJSON(map[string]any{
		"claim_id": b.claim, "reward": b.reward, "mode": "human", "acceptance_criteria": "需要提供原始出处链接和截图",
		"deadline": deadline.Format(time.RFC3339),
	}))
	if err != nil {
		return err
	}
	if call.code != http.StatusCreated {
		return fmt.Errorf("publish: %d %s", call.code, call.resp)
	}
	var d oapi.BountyDetail
	if err := json.Unmarshal([]byte(call.resp), &d); err != nil {
		return err
	}
	b.id = d.Bounty.Id
	for _, s := range b.path.steps {
		if s == "b9" {
			if err := c.b9Twice(ctx, b.id, tm); err != nil {
				return err
			}
			continue
		}
		user, body := b.taker, ""
		switch s {
		case "cancel", "accept":
			user = b.poster
		case "reject":
			user, body = b.poster, consReject
		case "submit":
			body = consSubmission
		}
		call, err := c.twice(ctx, s, "/api/v1/bounties/"+b.id+"/"+s, user, body)
		if err != nil {
			return err
		}
		if call.code != http.StatusOK {
			return fmt.Errorf("%s: %d %s", s, call.code, call.resp)
		}
	}
	return nil
}

// b9 applies precheck_passed to id in one transaction, the way the ai-result consumer will (FR-BT-5): lock the row,
// then the transition function. tm is read before the transaction (AGENTS.md §8).
func (c *consHarness) b9(ctx context.Context, id string, tm bounty.Timing) error {
	return db.InTx(ctx, c.pool, func(tx pgx.Tx) error {
		b, err := bountydb.New(tx).LockBounty(ctx, id)
		if err != nil {
			return err
		}
		_, err = c.bountySvc.ApplyWith(ctx, tx, b, bounty.TrigPrecheckPassed, nil, c.clk.Now(), bounty.Effects{Timing: tm})
		return err
	})
}

func (c *consHarness) b9Twice(ctx context.Context, id string, tm bounty.Timing) error {
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.b9(ctx, id, tm)
		}(i)
	}
	wg.Wait()
	var ok, refused int
	for _, err := range errs {
		var ye *yterr.Error
		switch {
		case err == nil:
			ok++
		case errors.As(err, &ye) && ye.Status == http.StatusConflict:
			refused++
		default:
			return fmt.Errorf("b9: %w", err)
		}
	}
	if ok != 1 || refused != 1 {
		return fmt.Errorf("b9 twice: %d applied, %d refused (want 1 and 1): %v", ok, refused, errs)
	}
	return nil
}

// scanBatch is the batch size cmd/worker uses (bountyScanBatch).
const scanBatch = 200

// drainTwice runs scan in two workers at once, each until a run moves nothing, then once more, which must move
// nothing; it returns how many rows the workers moved. The clock jump of the test makes every due row of the shared
// database due as well (rows other tests left behind: thousands in a long-lived namespace database), hence the drain
// loop and the generous time limit. Goroutine-safe.
func drainTwice(name string, scan func(context.Context) (int, error)) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	errs := make([]error, 2)
	moved := make([]int, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				n, err := scan(ctx)
				moved[i] += n
				if err != nil || n == 0 {
					errs[i] = err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	total := moved[0] + moved[1]
	if err := errors.Join(errs...); err != nil {
		return total, fmt.Errorf("%s (after moving %d): %w", name, total, err)
	}
	n, err := scan(ctx)
	if err != nil {
		return total, fmt.Errorf("%s: %w", name, err)
	}
	if n != 0 {
		return total, fmt.Errorf("%s: a run after the drain moved %d", name, n)
	}
	return total, nil
}

// scans drains the four timeout scans of cmd/worker at the harness clock, all at once, each with its own service as
// cmd/worker builds it.
func (c *consHarness) scans(t *testing.T) {
	t.Helper()
	w := bounty.NewService(bounty.Deps{Pool: c.pool, Clock: c.clk})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	moved := map[string]int{}
	for name, scan := range map[string]func(context.Context) (int, error){
		"deadline":    func(ctx context.Context) (int, error) { return w.ExpireDeadlines(ctx, c.pool, scanBatch) },
		"acceptance":  func(ctx context.Context) (int, error) { return w.AutoAccept(ctx, c.pool, scanBatch) },
		"response":    func(ctx context.Context) (int, error) { return w.AutoAcceptResult(ctx, c.pool, scanBatch) },
		"topup close": func(ctx context.Context) (int, error) { return c.ledgerSvc.CloseExpiredTopups(ctx, scanBatch) },
	} {
		wg.Add(1)
		go func(name string, scan func(context.Context) (int, error)) {
			defer wg.Done()
			n, err := drainTwice(name, scan)
			mu.Lock()
			defer mu.Unlock()
			moved[name] = n
			if err != nil {
				errs = append(errs, err)
			}
		}(name, scan)
	}
	wg.Wait()
	t.Logf("scans moved (all due rows of the database, not only this test's): %v", moved)
	require.NoError(t, errors.Join(errs...))
}

// consSnap is everything a replay or a repeated scan must leave untouched for the test's users and objects.
type consSnap struct {
	balances                       map[string]string // "user.kind" → "balance/v<version>"
	business                       map[string]string // bounty id → "status/hold_state/v<version>", order id → "status"
	txns, entries, events, outboxN int64
}

func (c *consHarness) snapshot(users, objects []string) consSnap {
	c.t.Helper()
	s := consSnap{balances: map[string]string{}, business: map[string]string{}}
	pairs := func(into map[string]string, sql string, arg []string) {
		rows, err := c.pool.Query(context.Background(), sql, arg)
		require.NoError(c.t, err)
		defer rows.Close()
		for rows.Next() {
			var k, v string
			require.NoError(c.t, rows.Scan(&k, &v))
			into[k] = v
		}
		require.NoError(c.t, rows.Err())
	}
	pairs(s.balances, `SELECT owner_id::text || '.' || kind, balance::text || '/v' || version::text
		FROM ledger_accounts WHERE owner_type = 'user' AND owner_id::text = ANY($1::text[])`, users)
	pairs(s.business, `SELECT id::text, status || '/' || hold_state || '/v' || version::text
		FROM bounties WHERE id::text = ANY($1::text[])`, objects)
	pairs(s.business, `SELECT id::text, status FROM topup_orders WHERE id::text = ANY($1::text[])`, objects)
	s.txns = c.count(`SELECT count(*) FROM ledger_txns WHERE ref_id::text = ANY($1::text[])`, objects)
	s.entries = c.count(`SELECT count(*) FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
		WHERE a.owner_type = 'user' AND a.owner_id::text = ANY($1::text[])`, users)
	s.events = c.count(`SELECT count(*) FROM bounty_events WHERE bounty_id::text = ANY($1::text[])`, objects)
	s.outboxN = c.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id::text = ANY($1::text[])`, objects)
	return s
}

// requireGlobalLedgerInvariants: docs/state-machines.md §7 over the whole database (the ones that hold whatever other
// tests left behind): Σ balances = 0, every txn balanced, no negative user balance.
func requireGlobalLedgerInvariants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var n int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(SUM(balance),0) FROM ledger_accounts`).Scan(&n))
	require.Zero(t, n, "Σ over all accounts must be 0")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT txn_id FROM ledger_entries GROUP BY txn_id
		HAVING SUM(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0) x`).Scan(&n))
	require.Zero(t, n, "every txn_id: debits = credits")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ledger_accounts WHERE owner_type='user' AND balance < 0`).Scan(&n))
	require.Zero(t, n, "no negative user balance")
}

// querier is a pool or an open transaction (the drift test reconciles inside a transaction it rolls back).
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// reconRow: a user's balances rebuilt from business tables (exp*) next to the ledger's cached balances.
type reconRow struct {
	user                    string
	expAvailable, available int64
	expFrozen, frozen       int64
}

// reconcileBalancesSQL rebuilds available and frozen of every user in $1 from business data only:
//
//	available = Σ paid top-ups − Σ fees of own bounties − Σ (reward + hold) of own live bounties
//	            − Σ reward of own completed bounties + Σ reward of completed bounties taken
//	frozen    = Σ (reward + hold) of own live bounties (docs/state-machines.md §7, the last invariant)
//
// A refunded or cancelled bounty costs its poster the fee only; the hold always comes back except in B14 (M7).
const reconcileBalancesSQL = `
WITH u AS (SELECT DISTINCT unnest($1::text[]) AS id),
topup AS (
  SELECT user_id::text AS id, SUM(points)::bigint AS s FROM topup_orders
  WHERE status = 'paid' AND user_id::text = ANY($1::text[]) GROUP BY 1),
posted AS (
  SELECT poster_id::text AS id, SUM(fee)::bigint AS fee,
         COALESCE(SUM(reward + compensation_hold) FILTER (WHERE status NOT IN ('completed','refunded','cancelled')), 0)::bigint AS live,
         COALESCE(SUM(reward) FILTER (WHERE status = 'completed'), 0)::bigint AS paid_out
  FROM bounties WHERE poster_id::text = ANY($1::text[]) GROUP BY 1),
earned AS (
  SELECT taker_id::text AS id, SUM(reward)::bigint AS s FROM bounties
  WHERE status = 'completed' AND taker_id::text = ANY($1::text[]) GROUP BY 1),
actual AS (
  SELECT owner_id::text AS id,
         COALESCE(SUM(balance) FILTER (WHERE kind = 'available'), 0)::bigint AS available,
         COALESCE(SUM(balance) FILTER (WHERE kind = 'frozen'), 0)::bigint AS frozen
  FROM ledger_accounts WHERE owner_type = 'user' AND owner_id::text = ANY($1::text[]) GROUP BY 1)
SELECT u.id,
       COALESCE(t.s, 0) - COALESCE(p.fee, 0) - COALESCE(p.live, 0) - COALESCE(p.paid_out, 0) + COALESCE(e.s, 0),
       COALESCE(a.available, 0),
       COALESCE(p.live, 0),
       COALESCE(a.frozen, 0)
FROM u LEFT JOIN topup t USING (id) LEFT JOIN posted p USING (id) LEFT JOIN earned e USING (id) LEFT JOIN actual a USING (id)
ORDER BY u.id`

// reconcileEntriesSQL: a user account whose cached balance differs from Σ credits − Σ debits of its entries.
const reconcileEntriesSQL = `
SELECT a.owner_id::text || '.' || a.kind, a.balance,
       COALESCE(SUM(CASE e.direction WHEN 'credit' THEN e.amount ELSE -e.amount END), 0)::bigint
FROM ledger_accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
WHERE a.owner_type = 'user' AND a.owner_id::text = ANY($1::text[])
GROUP BY a.id
HAVING a.balance <> COALESCE(SUM(CASE e.direction WHEN 'credit' THEN e.amount ELSE -e.amount END), 0)`

// reconcilePostingsSQL: a bounty whose postings or hold_state do not match its status. Live: publish only, hold held.
// completed: publish, settle, hold_release. refunded or cancelled: publish, refund, hold_release. Hold released.
const reconcilePostingsSQL = `
WITH b AS (SELECT id, status, hold_state FROM bounties WHERE poster_id::text = ANY($1::text[])),
k AS (
  SELECT b.id, string_agg(split_part(t.biz_key, ':', 3), ',' ORDER BY split_part(t.biz_key, ':', 3)) AS keys
  FROM b JOIN ledger_txns t ON t.biz_type = 'bounty' AND t.ref_id = b.id GROUP BY b.id)
SELECT b.id::text, b.status, b.hold_state, COALESCE(k.keys, '')
FROM b LEFT JOIN k USING (id)
WHERE COALESCE(k.keys, '') <> CASE
        WHEN b.status = 'completed' THEN 'hold_release,publish,settle'
        WHEN b.status IN ('refunded', 'cancelled') THEN 'hold_release,publish,refund'
        ELSE 'publish' END
   OR b.hold_state <> CASE WHEN b.status IN ('completed', 'refunded', 'cancelled') THEN 'released' ELSE 'held' END`

// reconcileFeesSQL: a bounty whose postings did not credit platform_income exactly its fee, or ever debited it (a
// fee returned; FR-BT-2: never).
const reconcileFeesSQL = `
SELECT b.id::text, x.cr, x.dr, b.fee
FROM bounties b
CROSS JOIN LATERAL (
  SELECT COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'credit'), 0)::bigint AS cr,
         COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'debit'), 0)::bigint AS dr
  FROM ledger_txns t
  JOIN ledger_entries e ON e.txn_id = t.id
  JOIN ledger_accounts a ON a.id = e.account_id AND a.kind = 'platform_income'
  WHERE t.biz_type = 'bounty' AND t.ref_id = b.id) x
WHERE b.poster_id::text = ANY($1::text[]) AND (x.cr <> b.fee OR x.dr <> 0)`

// reconcileTopupsSQL: an order of a user in $1 where "paid" and "exactly one credit, the one the order points to"
// disagree (a pending or closed order has no credit).
const reconcileTopupsSQL = `
SELECT o.id::text, o.status, x.n
FROM topup_orders o
CROSS JOIN LATERAL (
  SELECT count(*) AS n, MIN(t.id) AS tid FROM ledger_txns t WHERE t.biz_type = 'topup' AND t.ref_id = o.id) x
WHERE o.user_id::text = ANY($1::text[])
  AND ((o.status = 'paid') <> (x.n = 1) OR x.n > 1 OR (o.status = 'paid' AND o.txn_id IS DISTINCT FROM x.tid))`

// reconcileScopeSQL: a bounty this reconciliation cannot judge: arbitration postings (M7), or mode=ai (no hold, so no
// hold_release; publishing it answers AI_UNAVAILABLE until M3). The checks above cover mode=human bounties and the M1
// postings only; P-TIP, P-SHOP and P-ADJUST (later milestones) would show up as balance differences, so the M5
// reconcile job must extend them before reusing this SQL (CI-A-008).
const reconcileScopeSQL = `
SELECT b.id::text, CASE WHEN b.mode = 'ai' THEN 'mode=ai' ELSE 'arbitration' END FROM bounties b
WHERE b.poster_id::text = ANY($1::text[])
  AND (b.mode = 'ai' OR b.hold_state = 'consumed'
       OR EXISTS (SELECT 1 FROM bounty_events e WHERE e.bounty_id = b.id AND e.to_status = 'arbitrating'))`

// reconcile runs every check for users and returns the rebuilt balances and one line per difference.
func reconcile(ctx context.Context, q querier, users []string) ([]reconRow, []string, error) {
	var out []reconRow
	var probs []string
	steps := []struct {
		sql  string
		scan func(pgx.Rows) error
	}{
		{reconcileBalancesSQL, func(r pgx.Rows) error {
			var row reconRow
			if err := r.Scan(&row.user, &row.expAvailable, &row.available, &row.expFrozen, &row.frozen); err != nil {
				return err
			}
			out = append(out, row)
			if row.available != row.expAvailable || row.frozen != row.expFrozen {
				probs = append(probs, fmt.Sprintf("balance %s: available ledger=%d business=%d, frozen ledger=%d business=%d",
					row.user, row.available, row.expAvailable, row.frozen, row.expFrozen))
			}
			return nil
		}},
		{reconcileEntriesSQL, func(r pgx.Rows) error {
			var acct string
			var cached, sum int64
			if err := r.Scan(&acct, &cached, &sum); err != nil {
				return err
			}
			probs = append(probs, fmt.Sprintf("entries %s: cached=%d Σentries=%d", acct, cached, sum))
			return nil
		}},
		{reconcilePostingsSQL, func(r pgx.Rows) error {
			var id, status, hold, keys string
			if err := r.Scan(&id, &status, &hold, &keys); err != nil {
				return err
			}
			probs = append(probs, fmt.Sprintf("postings %s: status %s, hold %s, postings [%s]", id, status, hold, keys))
			return nil
		}},
		{reconcileFeesSQL, func(r pgx.Rows) error {
			var id string
			var cr, dr, fee int64
			if err := r.Scan(&id, &cr, &dr, &fee); err != nil {
				return err
			}
			probs = append(probs, fmt.Sprintf("fee %s: platform_income credit=%d debit=%d, fee=%d", id, cr, dr, fee))
			return nil
		}},
		{reconcileTopupsSQL, func(r pgx.Rows) error {
			var id, status string
			var n int64
			if err := r.Scan(&id, &status, &n); err != nil {
				return err
			}
			probs = append(probs, fmt.Sprintf("topup %s: status %s, %d credit txns", id, status, n))
			return nil
		}},
		{reconcileScopeSQL, func(r pgx.Rows) error {
			var id, why string
			if err := r.Scan(&id, &why); err != nil {
				return err
			}
			probs = append(probs, fmt.Sprintf("scope %s: %s is outside this reconciliation", id, why))
			return nil
		}},
	}
	for _, s := range steps {
		rows, err := q.Query(ctx, s.sql, users)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			if err := s.scan(rows); err != nil {
				rows.Close()
				return nil, nil, err
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	return out, probs, nil
}

// consModel computes every user's (available, frozen) from the paths alone, without reading the database.
func consModel(bs []*consBounty, posters, takers []string, posterPoints, takerPoints int64) map[string][2]int64 {
	m := map[string][2]int64{}
	for _, p := range posters {
		m[p] = [2]int64{posterPoints, 0}
	}
	for _, u := range takers {
		m[u] = [2]int64{takerPoints, 0}
	}
	for _, b := range bs {
		r, hold := b.reward, consHold(b.reward)
		p := m[b.poster]
		p[0]-- // the fee, never returned
		switch {
		case !b.path.final.Terminal():
			p[0], p[1] = p[0]-r-hold, p[1]+r+hold
		case b.path.final == bounty.StatusCompleted:
			p[0] -= r
			tk := m[b.taker]
			tk[0] += r
			m[b.taker] = tk
		}
		m[b.poster] = p
	}
	return m
}

// TestNfrCons_MixedLoadReconciles_Integration: 8 posters and 19 takers on a pool of 8 connections.
//
//  1. Top-ups through the real ledger API: every createTopup is sent twice under one key, every callback three times
//     at once (E43). Each poster also opens a second order that is never paid; 31 minutes later its late callback races
//     two close scans (E44): the order is closed and credits nothing.
//  2. Each poster publishes one bounty per M1 path (consPaths: B3, B4, B6, B10 by hand and by scan, B12 by hand and by
//     scan, and three states left in flight), all 80 chains at once, every HTTP step twice under one key, B9 twice.
//  3. 50 hours later the four timeout scans run, two workers each, then once more (nothing moves).
//  4. Every recorded call is replayed in order: the same answer (Idempotent-Replayed: true for keyed calls), and no
//     balance, version, posting, entry, event or outbox row changes. The scans run once more, also changing nothing.
//  5. Reconciliation: balances rebuilt from business tables = an independent Go model of the paths = the ledger; every
//     bounty's postings match its status, no fee returned, only paid orders credited; global invariants hold.
func TestNfrCons_MixedLoadReconciles_Integration(t *testing.T) {
	const posters, perTaker = 8, 3
	const posterCNY, takerCNY = 150, 10
	c := newConsHarness(t, 8)
	t0 := c.clk.Now()
	tm, err := c.bountySvc.TimingConfig(context.Background())
	require.NoError(t, err)

	ps := make([]string, posters)
	claims := make([]string, posters)
	for i := range ps {
		ps[i] = c.user()
		claims[i] = testenv.NewClaim(t, c.pool, c.user(), false).ID
	}
	var bs []*consBounty
	var takers []string // each takes at most perTaker bounties, so E51 (3 unfinished per taker) never refuses
	nTakes := 0
	for i := range ps {
		for j, p := range consPaths {
			b := &consBounty{poster: ps[i], claim: claims[i], path: p, reward: consRewards[(i+j)%len(consRewards)]}
			if p.takes() {
				if nTakes%perTaker == 0 {
					takers = append(takers, c.taker())
				}
				b.taker = takers[len(takers)-1]
				nTakes++
			}
			bs = append(bs, b)
		}
	}
	users := append(append([]string{}, ps...), takers...)
	t.Logf("%d posters, %d takers, %d bounties", len(ps), len(takers), len(bs))

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var mu sync.Mutex
	var fails []string
	fail := func(format string, a ...any) {
		mu.Lock()
		fails = append(fails, fmt.Sprintf(format, a...))
		mu.Unlock()
	}

	// 1. top-ups
	var orders, unpaid []string
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Add(1)
		go func(u string, poster bool) {
			defer wg.Done()
			cny := takerCNY
			if poster {
				cny = posterCNY
			}
			o, err := c.topup(ctx, u, cny)
			if err != nil {
				fail("%v", err)
				return
			}
			cb, err := c.callbacks(ctx, o)
			if err != nil {
				fail("%v", err)
				return
			}
			if cb.code != http.StatusOK || !strings.Contains(cb.resp, `"status":"paid"`) {
				fail("callback %s: %d %s", o, cb.code, cb.resp)
			}
			mu.Lock()
			orders = append(orders, o)
			mu.Unlock()
			if poster {
				o2, err := c.topup(ctx, u, 10)
				if err != nil {
					fail("%v", err)
					return
				}
				mu.Lock()
				orders, unpaid = append(orders, o2), append(unpaid, o2)
				mu.Unlock()
			}
		}(u, i < posters)
	}
	wg.Wait()
	require.Empty(t, fails)

	c.clk.Set(t0.Add(31 * time.Minute)) // past topup.close_minutes (30)
	for _, o := range unpaid {
		wg.Add(1)
		go func(o string) {
			defer wg.Done()
			cb, err := c.callbacks(ctx, o)
			if err != nil {
				fail("%v", err)
				return
			}
			if cb.code != http.StatusConflict || errCodeOf(cb.resp) != string(oapi.ILLEGALSTATETRANSITION) {
				fail("late callback %s: %d %s", o, cb.code, cb.resp)
			}
		}(o)
	}
	_, closeErr := drainTwice("topup close", func(ctx context.Context) (int, error) {
		return c.ledgerSvc.CloseExpiredTopups(ctx, scanBatch)
	})
	wg.Wait()
	require.NoError(t, closeErr)
	require.Empty(t, fails)
	for _, o := range unpaid {
		assert.Equal(t, "closed", c.str(`SELECT status FROM topup_orders WHERE id=$1`, o), o)
	}

	// 2. every bounty chain at once
	c.clk.Set(t0.Add(time.Hour))
	start := time.Now()
	for _, b := range bs {
		wg.Add(1)
		go func(b *consBounty) {
			defer wg.Done()
			if err := c.chain(ctx, b, tm); err != nil {
				fail("%s (poster %s): %v", b.path.name, b.poster, err)
			}
		}(b)
	}
	wg.Wait()
	t.Logf("%d chains (every HTTP step sent twice) on an 8-connection pool took %s", len(bs), time.Since(start).Round(time.Millisecond))
	require.Empty(t, fails)

	// 3. timeouts: B9 and B11 ran at t0+1h, so their 48 h ran out at t0+49h; the short deadlines at t0+26h
	c.clk.Set(t0.Add(51 * time.Hour))
	c.scans(t)
	objects := append([]string{}, orders...)
	for _, b := range bs {
		objects = append(objects, b.id)
		assert.Equal(t, string(b.path.final), c.str(`SELECT status FROM bounties WHERE id=$1`, b.id), "%s: final status", b.path.name)
	}

	// 4. replay everything
	before := c.snapshot(users, objects)
	for _, call := range c.calls {
		w := c.post(context.Background(), call.path, call.user, call.key, call.body)
		require.Equal(t, call.code, w.Code, "replay %s %s: %s", call.name, call.path, w.Body.String())
		require.Equal(t, call.resp, norm(w.Body.Bytes()), "replay %s %s", call.name, call.path)
		if call.key != "" {
			require.Equal(t, "true", w.Header().Get(idempotency.HeaderReplayed), "replay %s %s", call.name, call.path)
		}
	}
	assert.Equal(t, before, c.snapshot(users, objects), "%d replays changed nothing", len(c.calls))
	c.scans(t)
	assert.Equal(t, before, c.snapshot(users, objects), "scans after the replays changed nothing")
	t.Logf("%d recorded calls replayed", len(c.calls))

	// 5. reconcile
	rows, probs, err := reconcile(context.Background(), c.pool, users)
	require.NoError(t, err)
	assert.Empty(t, probs, "reconciliation differences")
	model := consModel(bs, ps, takers, posterCNY*10, takerCNY*10)
	require.Len(t, rows, len(users))
	var frozen, live int64
	for _, r := range rows {
		m := model[r.user]
		assert.Equal(t, m, [2]int64{r.expAvailable, r.expFrozen}, "user %s: business rebuild = Go model", r.user)
		assert.Equal(t, m, [2]int64{r.available, r.frozen}, "user %s: ledger = Go model", r.user)
		frozen += r.frozen
	}
	for _, b := range bs {
		if !b.path.final.Terminal() {
			live += b.reward + consHold(b.reward)
		}
	}
	assert.Positive(t, live)
	assert.Equal(t, live, frozen, "Σ frozen of the test's users = Σ (reward + hold) of their live bounties")
	requireGlobalLedgerInvariants(t, c.pool)
}

// TestNfrCons_ReconcileCatchesDrift_Integration: the reconciliation is only worth something if it fails on a real
// difference. A small clean scenario reconciles to zero; then each kind of drift is written inside a transaction,
// reconciled in that transaction, and rolled back. Each must be reported by the check named in the case.
func TestNfrCons_ReconcileCatchesDrift_Integration(t *testing.T) {
	c := newConsHarness(t, 4)
	ctx := context.Background()
	tm, err := c.bountySvc.TimingConfig(ctx)
	require.NoError(t, err)
	poster, taker := c.user(), c.taker()
	claim := testenv.NewClaim(t, c.pool, c.user(), false).ID
	paid, err := c.topup(ctx, poster, 150)
	require.NoError(t, err)
	_, err = c.callbacks(ctx, paid)
	require.NoError(t, err)
	pending, err := c.topup(ctx, poster, 10)
	require.NoError(t, err)

	bountyOf := map[string]string{}
	for _, name := range []string{"B10 accept", "B4 cancel", "stays open"} {
		b := &consBounty{poster: poster, taker: taker, claim: claim, path: pathNamed(name), reward: 33}
		require.NoError(t, c.chain(ctx, b, tm))
		bountyOf[name] = b.id
	}
	completed, cancelled, open := bountyOf["B10 accept"], bountyOf["B4 cancel"], bountyOf["stays open"]
	users := []string{poster, taker}
	_, probs, err := reconcile(ctx, c.pool, users)
	require.NoError(t, err)
	require.Empty(t, probs, "the clean scenario reconciles to zero")

	lp := ledger.NewPoster(c.clk, outbox.ProducerServer)
	cases := []struct {
		name   string
		mutate func(tx pgx.Tx) error
		want   []string
	}{
		{"cached balance edited", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE ledger_accounts SET balance = balance + 1
				WHERE owner_type = 'user' AND owner_id = $1 AND kind = 'available'`, poster)
			return err
		}, []string{"balance " + poster, "entries " + poster + ".available"}},
		{"fee returned", func(tx pgx.Tx) error {
			_, err := lp.Post(ctx, tx, ledger.Posting{
				Key: ledger.BizBounty + ":" + cancelled + ":fee_refund", BizType: ledger.BizBounty, RefType: ledger.RefBounty,
				RefID: cancelled, Legs: []ledger.Leg{{From: ledger.PlatformIncome(), To: ledger.UserAvailable(poster), Amount: 1}},
			})
			return err
		}, []string{"balance " + poster, "postings " + cancelled, "fee " + cancelled}},
		{"settle posted again under another key", func(tx pgx.Tx) error {
			p := ledger.SettlePosting(completed, poster, taker, 33) // paid from the open bounty's frozen 33 + 6
			p.Key += "_again"
			_, err := lp.Post(ctx, tx, p)
			return err
		}, []string{"balance " + poster, "balance " + taker, "postings " + completed}},
		{"status completed without postings", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE bounties SET status = 'completed', taker_id = $2, hold_state = 'released'
				WHERE id = $1`, open, taker)
			return err
		}, []string{"balance " + poster, "balance " + taker, "postings " + open}},
		{"order marked paid without a credit", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE topup_orders SET status = 'paid', paid_at = now() WHERE id = $1`, pending)
			return err
		}, []string{"balance " + poster, "topup " + pending}},
		{"hold consumed by arbitration (M7)", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE bounties SET hold_state = 'consumed' WHERE id = $1`, completed)
			return err
		}, []string{"scope " + completed, "postings " + completed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := c.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			require.NoError(t, tc.mutate(tx))
			_, probs, err := reconcile(ctx, tx, users)
			require.NoError(t, err)
			for _, w := range tc.want {
				assert.True(t, hasLinePrefix(probs, w), "want a %q line, got %q", w, probs)
			}
			assert.Len(t, probs, len(tc.want), "exactly the named checks fire, nothing else: %q", probs)
		})
	}
	_, probs, err = reconcile(ctx, c.pool, users)
	require.NoError(t, err)
	require.Empty(t, probs, "every drift was rolled back")
}

func hasLinePrefix(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

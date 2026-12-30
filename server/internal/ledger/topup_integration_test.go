//go:build integration

package ledger

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

func topupFailures(from string) float64 {
	return metrics.Value("state_transition_failures_total",
		map[string]string{"machine": TopupMachine, "from": from, "to": "paid"})
}

// Happy path: order → callback → points visible at once, one P-TOPUP txn, entries and both outbox events.
func TestFR_AC_3_TopupCreditsAvailable(t *testing.T) {
	h := newHarness(t)
	u := h.user()

	w := h.do(http.MethodPost, "/api/v1/topup", u, newKey(), map[string]any{"amount_cny": 100})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	o := decode[map[string]any](t, w)
	order := o["id"].(string)
	require.Equal(t, "pending", o["status"])
	require.EqualValues(t, 100, o["amount_cny"])
	require.EqualValues(t, 1000, o["points"], "1 元 = 10 积分")
	require.Equal(t, "/mock-gateway/topup/"+order, o["pay_url"])
	exp, err := time.Parse(time.RFC3339Nano, o["expires_at"].(string))
	require.NoError(t, err)
	require.WithinDuration(t, h.clk.Now().Add(30*time.Minute), exp, time.Second)

	w = h.do(http.MethodGet, "/api/v1/wallet", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.EqualValues(t, 0, decode[map[string]any](t, w)["available"], "initial points are 0")

	w = h.callback(order, "g-"+order)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "paid", decode[map[string]any](t, w)["status"])

	w = h.do(http.MethodGet, "/api/v1/wallet", u, "", nil)
	wal := decode[map[string]any](t, w)
	require.EqualValues(t, 1000, wal["available"], "credit visible immediately (strong consistency)")
	require.EqualValues(t, 0, wal["frozen"])

	w = h.do(http.MethodGet, "/api/v1/topup/"+order, u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "paid", decode[map[string]any](t, w)["status"])

	w = h.do(http.MethodGet, "/api/v1/wallet/ledger", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	pg := decode[map[string]any](t, w)
	items := pg["items"].([]any)
	require.Len(t, items, 1)
	it := items[0].(map[string]any)
	require.Equal(t, "topup", it["biz_type"])
	require.Equal(t, "topup_order", it["ref_type"])
	require.Equal(t, order, it["ref_id"])
	require.Equal(t, "available", it["account_kind"])
	require.Equal(t, "credit", it["direction"])
	require.EqualValues(t, 1000, it["amount"])
	require.Equal(t, "充值入账", it["description"])
	require.EqualValues(t, 1, pg["total"])
	require.Equal(t, false, pg["has_more"])

	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "topup:"+order+":credit"))
	env := h.outboxEnvelope("topup.completed", order)
	require.Equal(t, "topup_order", env.AggregateType)
	require.Equal(t, "server", env.Producer)
	p := env.Payload.(map[string]any)
	require.Equal(t, map[string]any{"order_id": order, "user_id": u, "points": float64(1000)}, p)
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM outbox_events WHERE event_type='ledger.posted' AND partition_key=$1 AND topic='ledger.events'`, order))
	requireLedgerInvariants(t, h.pool)
}

// getWallet returns bounty_fees from config_params (CI-C-004 (4)): publish_fee = bounty.publish_fee, and
// compensation_percent = the sum of the three arbitration.compensation_pct_* shares (1 and 10 + 9 + 1 = 20 by the
// seed), for a user without accounts too.
func TestFR_AC_3_WalletBountyFees(t *testing.T) {
	h := newHarness(t)
	var fee, pct int64
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT
		(SELECT (value #>> '{}')::bigint FROM config_params WHERE key = 'bounty.publish_fee'),
		(SELECT sum((value #>> '{}')::bigint) FROM config_params WHERE key IN ('arbitration.compensation_pct_taker',
			'arbitration.compensation_pct_arbitrators', 'arbitration.compensation_pct_platform'))`).Scan(&fee, &pct))
	require.EqualValues(t, 1, fee, "seed 0002")
	require.EqualValues(t, 20, pct, "seed 0002")

	w := h.do(http.MethodGet, "/api/v1/wallet", h.user(), "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	wal := decode[map[string]any](t, w)
	require.Equal(t, map[string]any{"publish_fee": float64(fee), "compensation_percent": float64(pct)}, wal["bounty_fees"])
}

// E42: amount not an integer or outside 10–5000 yuan → 400 VALIDATION_FAILED, no order created.
func TestFR_AC_3_E42_AmountOutOfRangeOrNotInteger(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	bad := []string{
		`{"amount_cny": 9}`, `{"amount_cny": 5001}`, `{"amount_cny": 0}`, `{"amount_cny": -10}`,
		`{"amount_cny": 10.5}`, `{"amount_cny": 100.0}`, `{"amount_cny": 1e2}`, `{"amount_cny": "100"}`,
		`{"amount_cny": null}`, `{}`, `[]`, `not json`,
	}
	for _, b := range bad {
		w := h.do(http.MethodPost, "/api/v1/topup", u, newKey(), b)
		require.Equal(t, http.StatusBadRequest, w.Code, b)
		require.Equal(t, "VALIDATION_FAILED", errCode(t, w), b)
	}
	require.Zero(t, h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1`, u), "no order created")
	w := h.do(http.MethodPost, "/api/v1/topup", u, newKey(), `{"amount_cny": 9}`)
	body := decode[map[string]any](t, w)
	require.Equal(t, "充值金额须为 10 到 5000 元之间的整数", body["message"])
	require.Equal(t, "amount_cny", body["details"].(map[string]any)["fields"].([]any)[0].(map[string]any)["field"])

	for _, cny := range []int{10, 5000} { // both bounds are allowed
		w := h.do(http.MethodPost, "/api/v1/topup", u, newKey(), map[string]any{"amount_cny": cny})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.EqualValues(t, cny*10, decode[map[string]any](t, w)["points"])
	}
}

// E43: duplicate or late callbacks credit once and return the first result — sequentially and concurrently.
func TestFR_AC_3_E43_DuplicateCallbackCreditsOnce(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	order := h.createTopup(u, 50)

	first := h.callback(order, "g-first-"+order)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	for i := 0; i < 3; i++ {
		w := h.callback(order, "g-first-"+order)
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, first.Body.String(), w.Body.String(), "replay returns the first result")
	}
	h.clk.Advance(2 * time.Hour) // a late duplicate after the close window still returns the first result
	w := h.callback(order, "g-late-"+order)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, first.Body.String(), w.Body.String())
	require.EqualValues(t, 500, h.balance(u, KindAvailable), "credited exactly once")

	// concurrent: 20 callbacks race on one fresh order
	h.clk.Set(time.Now().UTC())
	order2 := h.createTopup(u, 10)
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.callback(order2, "g-"+order2).Code
		}(i)
	}
	wg.Wait()
	for _, c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
	require.EqualValues(t, 600, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "topup:"+order2+":credit"))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM outbox_events WHERE event_type='topup.completed' AND aggregate_id=$1`, order2))
	requireLedgerInvariants(t, h.pool)
}

// E44: the user closes the payment page. The order stays pending; a callback inside the window still credits once;
// after topup.close_minutes the scan closes it without a posting, and a later callback is refused with 409.
func TestFR_AC_3_E44_PageClosedOrderStaysPendingThenCloses(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	ctx := context.Background()

	late := h.createTopup(u, 20)   // paid late, inside the window
	unpaid := h.createTopup(u, 30) // never paid

	h.clk.Advance(29 * time.Minute)
	_, err := h.svc.CloseExpiredTopups(ctx, 100)
	require.NoError(t, err)
	for _, o := range []string{late, unpaid} {
		w := h.do(http.MethodGet, "/api/v1/topup/"+o, u, "", nil)
		require.Equal(t, "pending", decode[map[string]any](t, w)["status"], "still pending before 30 min")
	}
	w := h.callback(late, "g-"+late)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.EqualValues(t, 200, h.balance(u, KindAvailable))

	h.clk.Advance(time.Minute) // exactly 30 min
	refused := topupFailures("pending")
	w = h.callback(unpaid, "g-"+unpaid)
	require.Equal(t, http.StatusConflict, w.Code, "expired order refuses the callback even before the scan ran")
	require.Equal(t, "ILLEGAL_STATE_TRANSITION", errCode(t, w))
	require.Equal(t, refused+1, topupFailures("pending"), "CI-O-010: counted once, from pending to paid")

	n, err := h.svc.CloseExpiredTopups(ctx, 100)
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, 1)
	w = h.do(http.MethodGet, "/api/v1/topup/"+unpaid, u, "", nil)
	require.Equal(t, "closed", decode[map[string]any](t, w)["status"])
	w = h.do(http.MethodGet, "/api/v1/topup/"+late, u, "", nil)
	require.Equal(t, "paid", decode[map[string]any](t, w)["status"], "a paid order is never closed")

	refused = topupFailures("closed")
	w = h.callback(unpaid, "g-"+unpaid)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Equal(t, "ILLEGAL_STATE_TRANSITION", errCode(t, w))
	require.Equal(t, refused+1, topupFailures("closed"))
	require.EqualValues(t, 200, h.balance(u, KindAvailable), "closed order never credits")
	require.Zero(t, h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id=$1`, unpaid))

	// running the scan again changes nothing
	before := h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1 AND status='closed'`, u)
	_, err = h.svc.CloseExpiredTopups(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, before, h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1 AND status='closed'`, u))
}

// Idempotency-Key on createTopup: replay → same order, header Idempotent-Replayed; other body → 422;
// missing key → 400; concurrent copies of one key → exactly one order.
func TestFR_AC_3_CreateTopupIdempotencyKey(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	key := newKey()

	a := h.do(http.MethodPost, "/api/v1/topup", u, key, map[string]any{"amount_cny": 100})
	require.Equal(t, http.StatusCreated, a.Code)
	for i := 0; i < 3; i++ {
		b := h.do(http.MethodPost, "/api/v1/topup", u, key, `{ "amount_cny" : 100 }`)
		require.Equal(t, http.StatusCreated, b.Code)
		require.Equal(t, "true", b.Header().Get("Idempotent-Replayed"))
		require.JSONEq(t, a.Body.String(), b.Body.String())
	}
	require.Empty(t, a.Header().Get("Idempotent-Replayed"))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1`, u))

	w := h.do(http.MethodPost, "/api/v1/topup", u, key, map[string]any{"amount_cny": 200})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, w))

	for _, k := range []string{"", "short", "bad key with spaces"} {
		w = h.do(http.MethodPost, "/api/v1/topup", u, k, map[string]any{"amount_cny": 100})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", errCode(t, w))
	}

	// the same key belongs to each user separately
	other := h.user()
	w = h.do(http.MethodPost, "/api/v1/topup", other, key, map[string]any{"amount_cny": 100})
	require.Equal(t, http.StatusCreated, w.Code)
	require.Empty(t, w.Header().Get("Idempotent-Replayed"))

	// a failed request (E42) is not stored: retrying it gives 400 again (not a replay), and a corrected body with the
	// same key is accepted (not 422), because the error rolled the key back with everything else.
	k2 := newKey()
	for i := 0; i < 2; i++ {
		w = h.do(http.MethodPost, "/api/v1/topup", u, k2, map[string]any{"amount_cny": 1})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	}
	w = h.do(http.MethodPost, "/api/v1/topup", u, k2, map[string]any{"amount_cny": 10})
	require.Equal(t, http.StatusCreated, w.Code, "errors are not stored, so the key is still free")

	// concurrency: 16 copies of one request
	k3 := newKey()
	var wg sync.WaitGroup
	res := make([]*struct {
		code int
		id   string
	}, 16)
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := h.do(http.MethodPost, "/api/v1/topup", u, k3, map[string]any{"amount_cny": 30})
			x := &struct {
				code int
				id   string
			}{code: r.Code}
			if r.Code == http.StatusCreated {
				x.id = decode[map[string]any](t, r)["id"].(string)
			}
			res[i] = x
		}(i)
	}
	wg.Wait()
	ids := map[string]bool{}
	for _, r := range res {
		require.Contains(t, []int{http.StatusCreated, http.StatusConflict}, r.code)
		if r.code == http.StatusCreated {
			ids[r.id] = true
		}
	}
	require.Len(t, ids, 1, "every success names the same order")
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1 AND amount_cny=30`, u))
}

// Without Redis the PostgreSQL unique index alone serialises copies of one key: every copy gets 201 with the same
// order (the losers wait for the winner's commit and replay it), and one order exists.
func TestFR_AC_3_CreateTopupIdempotencyWithoutRedis(t *testing.T) {
	h := newHarnessWithoutRedis(t)
	u := h.user()
	key := newKey()
	var wg sync.WaitGroup
	bodies := make([]string, 16)
	codes := make([]int, 16)
	for i := range bodies {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.do(http.MethodPost, "/api/v1/topup", u, key, map[string]any{"amount_cny": 40})
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait()
	for i := range bodies {
		require.Equal(t, http.StatusCreated, codes[i], bodies[i])
		require.JSONEq(t, bodies[0], bodies[i])
	}
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM topup_orders WHERE user_id=$1`, u))
}

// Callback authentication: wrong signature → 403 (checked before the lookup), unknown order → 404.
func TestFR_AC_3_CallbackSignatureAndNotFound(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	order := h.createTopup(u, 10)

	w := h.do(http.MethodPost, "/api/v1/topup/"+order+"/callback", "", "", map[string]any{
		"gateway_ref": "g-1", "status": "success", "signature": Signature([]byte("wrong"), order, "g-1", "success"),
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "FORBIDDEN", errCode(t, w))

	w = h.do(http.MethodPost, "/api/v1/topup/"+order+"/callback", "", "", map[string]any{
		"gateway_ref": "g-2", "status": "success", "signature": Signature(testGatewaySecret, order, "g-1", "success"),
	})
	require.Equal(t, http.StatusForbidden, w.Code, "signature covers gateway_ref")

	w = h.do(http.MethodPost, "/api/v1/topup/"+order+"/callback", "", "", map[string]any{
		"gateway_ref": "g-3", "status": "failed", "signature": Signature(testGatewaySecret, order, "g-3", "failed"),
	})
	require.Equal(t, http.StatusBadRequest, w.Code)

	missing := ids.NewULID()
	w = h.callback(missing, "g-x")
	require.Equal(t, http.StatusNotFound, w.Code)
	w = h.callback("not-a-ulid", "g-x")
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Zero(t, h.balance(u, KindAvailable))
}

// Every wallet endpoint needs login (guest → 401 LOGIN_REQUIRED); another user's order is invisible (404).
func TestFR_AC_3_AuthAndOwnership(t *testing.T) {
	h := newHarness(t)
	u, other := h.user(), h.user()
	order := h.createTopup(u, 10)

	for _, r := range []struct{ m, p string }{
		{http.MethodPost, "/api/v1/topup"}, {http.MethodGet, "/api/v1/topup/" + order},
		{http.MethodGet, "/api/v1/wallet"}, {http.MethodGet, "/api/v1/wallet/ledger"},
	} {
		w := h.do(r.m, r.p, "", newKey(), map[string]any{"amount_cny": 10})
		require.Equal(t, http.StatusUnauthorized, w.Code, r.p)
		require.Equal(t, "LOGIN_REQUIRED", errCode(t, w), r.p)
	}
	w := h.do(http.MethodGet, "/api/v1/topup/"+order, other, "", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
	w = h.do(http.MethodGet, "/api/v1/topup/bad-id", u, "", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
}

// listLedger paging: newest first, page_size bound 50, has_more, bad params → 400.
func TestFR_AC_3_ListLedgerPaging(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	for i := 0; i < 3; i++ {
		h.fund(u, 10+i)
	}
	w := h.do(http.MethodGet, "/api/v1/wallet/ledger?page=1&page_size=2", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	p := decode[map[string]any](t, w)
	require.Len(t, p["items"], 2)
	require.EqualValues(t, 3, p["total"])
	require.Equal(t, true, p["has_more"])
	require.EqualValues(t, 120, p["items"].([]any)[0].(map[string]any)["amount"], "newest first")

	w = h.do(http.MethodGet, "/api/v1/wallet/ledger?page=2&page_size=2", u, "", nil)
	p = decode[map[string]any](t, w)
	require.Len(t, p["items"], 1)
	require.Equal(t, false, p["has_more"])

	for _, q := range []string{"page=0", "page=x", "page_size=51", "page_size=0"} {
		w = h.do(http.MethodGet, "/api/v1/wallet/ledger?"+q, u, "", nil)
		require.Equal(t, http.StatusBadRequest, w.Code, q)
		require.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	}
}

// config_params are read before the idempotency transaction opens: with a pool of 2 connections, 12 concurrent
// top-ups (8 users, one of them 5 times) all finish. A params cache miss inside the transaction would take a second
// pool connection while the request already holds one, exhaust the pool and hang.
func TestFR_AC_3_CreateTopupPoolBound_Integration(t *testing.T) {
	h := newHarnessMaxConns(t, 2)
	users := make([]string, 0, 12)
	busy := h.user()
	for i := 0; i < 7; i++ {
		users = append(users, h.user())
	}
	for i := 0; i < 5; i++ {
		users = append(users, busy)
	}

	// Every request gets a 30 s deadline: a request starved of a connection fails with an error status instead of
	// blocking forever (and pool.Close in the cleanup would wait for it).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, u := range users {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			w := h.doCtx(ctx, http.MethodPost, "/api/v1/topup", u, newKey(), map[string]any{"amount_cny": 100})
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(u)
	}
	wg.Wait()
	t.Logf("12 top-ups on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	require.Equal(t, map[int]int{http.StatusCreated: 12}, codes, "pool exhausted: requests starved for 30 s")
	require.EqualValues(t, 12, h.count(`SELECT count(*) FROM topup_orders WHERE user_id = ANY($1)`, users))
}

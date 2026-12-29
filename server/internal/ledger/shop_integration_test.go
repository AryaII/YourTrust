//go:build integration

package ledger

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// The seed items of db/migrations/0002_seed_config.up.sql.
const (
	shopItemFrame = "01SHP000000000000000000001" // 头像框：证据猎人, 50
	shopItemTheme = "01SHP000000000000000000002" // 个人主页主题：深色, 30
	shopItemBadge = "01SHP000000000000000000003" // 昵称标识：核实达人, 100
)

func (h *harness) buy(user, key string, body any) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/shop/orders", user, key, body)
}

func (h *harness) shopOrders(user string) int64 {
	return h.count(`SELECT count(*) FROM shop_orders WHERE user_id = $1`, user)
}

func (h *harness) shopTxns(user string) int64 {
	return h.count(`SELECT count(*) FROM ledger_txns t JOIN shop_orders o ON o.id = t.ref_id
		WHERE t.biz_type = 'shop' AND o.user_id = $1`, user)
}

// incomeOf is what the order's own txn credited to platform_income (not the global balance: the test database is
// shared, and other tests post fees at the same time).
func (h *harness) incomeOf(orderID string) int64 {
	return h.count(`SELECT COALESCE(SUM(e.amount), 0) FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
		WHERE e.ref_type = 'shop_order' AND e.ref_id = $1 AND a.kind = 'platform_income' AND e.direction = 'credit'`, orderID)
}

// shopItem inserts an item of this test (active or not) and returns its id.
func (h *harness) shopItem(name string, price int64, active bool) string {
	id := ids.NewULID()
	_, err := h.pool.Exec(context.Background(),
		`INSERT INTO shop_items (id, name, description, price, is_active) VALUES ($1, $2, NULL, $3, $4)`, id, name, price, active)
	require.NoError(h.t, err)
	return id
}

// requireReconcileClean runs the reconciliation scoped to users and expects no difference (P-SHOP is consumption,
// and every shop order has its posting).
func (h *harness) requireReconcileClean(users ...string) {
	h.t.Helper()
	ctx := context.Background()
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(h.t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	rep, err := Reconcile(ctx, tx, users, nil, testEvidences{}, h.clk.Now())
	require.NoError(h.t, err)
	require.Empty(h.t, rep.Diffs)
}

// TestFR_AC_4_OrderMovesPoints: an order takes the item's price from the buyer's available to platform_income in one
// balanced txn (P-SHOP) with a ledger.posted outbox row; the order row points to the txn; the answer is 201 with the
// order and item_name; the wallet shows 积分商城兑换; the reconciliation counts it as consumption and finds nothing.
func TestFR_AC_4_OrderMovesPoints_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)

	w := h.buy(u, newKey(), map[string]any{"item_id": shopItemFrame})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	o := decode[map[string]any](t, w)
	orderID := o["id"].(string)
	require.True(t, ids.ValidULID(orderID))
	require.Equal(t, shopItemFrame, o["item_id"])
	require.Equal(t, "头像框：证据猎人", o["item_name"])
	require.EqualValues(t, 50, o["price"])
	require.NotEmpty(t, o["created_at"])

	require.EqualValues(t, 50, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.balance(u, KindFrozen))
	require.EqualValues(t, 50, h.incomeOf(orderID))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM shop_orders o JOIN ledger_txns t ON t.id = o.txn_id
		WHERE o.id = $1 AND o.user_id = $2 AND o.item_id = $3 AND o.price = 50
		  AND t.biz_key = 'shop:' || o.id || ':pay' AND t.biz_type = 'shop' AND t.ref_type = 'shop_order' AND t.ref_id = o.id`,
		orderID, u, shopItemFrame))
	require.EqualValues(t, 2, h.count(`SELECT count(*) FROM ledger_entries WHERE ref_type = 'shop_order' AND ref_id = $1`, orderID))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM outbox_events WHERE event_type = 'ledger.posted'
		AND payload->'payload'->>'ref_id' = $1`, orderID))
	requireLedgerInvariants(t, h.pool)
	h.requireReconcileClean(u)

	w = h.do(http.MethodGet, "/api/v1/wallet/ledger", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	first := decode[map[string]any](t, w)["items"].([]any)[0].(map[string]any)
	require.Equal(t, "积分商城兑换", first["description"])
	require.Equal(t, "shop", first["biz_type"])
}

// TestFR_AC_4_ReplaySameKey: a repeated click (the same Idempotency-Key) makes one order ("重复点击只生成一单"): the
// first answer again with Idempotent-Replayed, one posting; with Redis and without it.
func TestFR_AC_4_ReplaySameKey_Integration(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) *harness{"redis": newHarness, "no-redis": newHarnessWithoutRedis} {
		t.Run(name, func(t *testing.T) {
			h := mk(t)
			u := h.user()
			h.fund(u, 10)
			key := newKey()
			first := h.buy(u, key, map[string]any{"item_id": shopItemTheme})
			require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
			again := h.buy(u, key, map[string]any{"item_id": shopItemTheme})
			require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
			require.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
			require.JSONEq(t, first.Body.String(), again.Body.String())
			require.EqualValues(t, 70, h.balance(u, KindAvailable))
			require.EqualValues(t, 1, h.shopOrders(u))
			require.EqualValues(t, 1, h.shopTxns(u))
		})
	}
}

// TestFR_AC_4_ConcurrentSameKey: 12 copies of one click with one key on a pool of 2 connections: exactly one order
// and one posting; every 2xx is that order; the others are 409 REQUEST_IN_PROGRESS.
func TestFR_AC_4_ConcurrentSameKey_Integration(t *testing.T) {
	for name, red := range map[string]bool{"redis": true, "no-redis": false} {
		t.Run(name, func(t *testing.T) {
			h := buildHarness(t, red, 2)
			u := h.user()
			h.fund(u, 10)
			key := newKey()
			res := h.burst(12, func(int) *httptest.ResponseRecorder {
				return h.buy(u, key, map[string]any{"item_id": shopItemTheme})
			})
			orders := map[string]bool{}
			for _, w := range res {
				switch w.Code {
				case http.StatusCreated:
					orders[decode[map[string]any](t, w)["id"].(string)] = true
				case http.StatusConflict:
					require.Equal(t, "REQUEST_IN_PROGRESS", errCode(t, w), w.Body.String())
				default:
					t.Fatalf("unexpected %d %s", w.Code, w.Body.String())
				}
			}
			require.Len(t, orders, 1, "every success is the same order")
			require.EqualValues(t, 70, h.balance(u, KindAvailable))
			require.EqualValues(t, 1, h.shopOrders(u))
			require.EqualValues(t, 1, h.shopTxns(u))
			requireLedgerInvariants(t, h.pool)
		})
	}
}

// TestFR_AC_4_ConcurrentSpendOneBalance: 12 orders of 50 with different keys race for 100 points on a pool of 2:
// exactly two win, the others are 409 INSUFFICIENT_BALANCE and leave no order row; the balance never goes below 0.
func TestFR_AC_4_ConcurrentSpendOneBalance_Integration(t *testing.T) {
	h := newHarnessMaxConns(t, 2)
	u := h.user()
	h.fund(u, 10)
	res := h.burst(12, func(int) *httptest.ResponseRecorder {
		return h.buy(u, newKey(), map[string]any{"item_id": shopItemFrame})
	})
	won := 0
	for _, w := range res {
		switch w.Code {
		case http.StatusCreated:
			won++
		case http.StatusConflict:
			require.Equal(t, "INSUFFICIENT_BALANCE", errCode(t, w), w.Body.String())
		default:
			t.Fatalf("unexpected %d %s", w.Code, w.Body.String())
		}
	}
	require.Equal(t, 2, won)
	require.EqualValues(t, 0, h.balance(u, KindAvailable))
	require.EqualValues(t, 2, h.shopOrders(u))
	require.EqualValues(t, 2, h.shopTxns(u))
	requireLedgerInvariants(t, h.pool)
	h.requireReconcileClean(u)
}

// TestFR_AC_4_ReplayAfterStoredResponseExpired: when the stored response of the key is gone (kept 7 days), the
// unique shop_orders.idem_key still makes a retry buy nothing: the same order, the same balance, even though the item
// was withdrawn since. The same key for another item is then 422 IDEMPOTENCY_KEY_REUSED (CI-A-032 (1)).
func TestFR_AC_4_ReplayAfterStoredResponseExpired_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	item := h.shopItem("测试商品：迟到重试", 40, true)
	key := newKey()
	first := h.buy(u, key, map[string]any{"item_id": item})
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	orderID := decode[map[string]any](t, first)["id"].(string)

	forget := func() {
		_, err := h.pool.Exec(context.Background(), `DELETE FROM idempotency_keys WHERE user_id = $1 AND key = $2`, u, key)
		require.NoError(t, err)
	}
	forget()
	_, err := h.pool.Exec(context.Background(), `UPDATE shop_items SET is_active = false WHERE id = $1`, item)
	require.NoError(t, err)
	again := h.buy(u, key, map[string]any{"item_id": item})
	require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
	require.Equal(t, orderID, decode[map[string]any](t, again)["id"])
	require.EqualValues(t, 60, h.balance(u, KindAvailable))

	forget()
	other := h.buy(u, key, map[string]any{"item_id": shopItemTheme})
	require.Equal(t, http.StatusUnprocessableEntity, other.Code, other.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, other))
	require.EqualValues(t, 60, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.shopOrders(u))
	require.EqualValues(t, 1, h.shopTxns(u))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_AC_4_SameKeyOtherBody: one key, another item → 422 IDEMPOTENCY_KEY_REUSED, nothing bought again.
func TestFR_AC_4_SameKeyOtherBody_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	key := newKey()
	require.Equal(t, http.StatusCreated, h.buy(u, key, map[string]any{"item_id": shopItemTheme}).Code)
	w := h.buy(u, key, map[string]any{"item_id": shopItemFrame})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, w))
	require.EqualValues(t, 70, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.shopOrders(u))
}

// TestFR_AC_4_TwoUsersSameKey: a key is scoped to its user, so two buyers who send the same key both buy.
func TestFR_AC_4_TwoUsersSameKey_Integration(t *testing.T) {
	h := newHarness(t)
	a, b := h.user(), h.user()
	h.fund(a, 10)
	h.fund(b, 10)
	key := newKey()
	require.Equal(t, http.StatusCreated, h.buy(a, key, map[string]any{"item_id": shopItemTheme}).Code)
	w := h.buy(b, key, map[string]any{"item_id": shopItemTheme})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.EqualValues(t, 70, h.balance(a, KindAvailable))
	require.EqualValues(t, 70, h.balance(b, KindAvailable))
}

// TestFR_AC_4_InsufficientBalance: available < price → 409 INSUFFICIENT_BALANCE with required/available; no order,
// no posting, no stored key (a retry after a top-up buys).
func TestFR_AC_4_InsufficientBalance_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10) // 100 points; the badge costs 100, the frame 50
	require.Equal(t, http.StatusCreated, h.buy(u, newKey(), map[string]any{"item_id": shopItemFrame}).Code)
	key := newKey()
	w := h.buy(u, key, map[string]any{"item_id": shopItemBadge})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "INSUFFICIENT_BALANCE", errCode(t, w))
	d := decode[map[string]any](t, w)["details"].(map[string]any)
	require.EqualValues(t, 100, d["required"])
	require.EqualValues(t, 50, d["available"])
	require.EqualValues(t, 50, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.shopOrders(u))
	require.EqualValues(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1 AND key = $2`, u, key))

	h.fund(u, 10)
	w = h.buy(u, key, map[string]any{"item_id": shopItemBadge})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.EqualValues(t, 50, h.balance(u, KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_AC_4_ItemValidation: an item_id that is missing or not a ULID → 400 rule ulid; an unknown or inactive item →
// 400 rule exists (CI-A-032 (2)); a body that is not JSON → 400. Nothing is bought.
func TestFR_AC_4_ItemValidation_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	inactive := h.shopItem("测试商品：已下架", 10, false)
	cases := map[string]struct {
		body any
		rule string
	}{
		"missing":   {map[string]any{}, "required"},
		"null":      {map[string]any{"item_id": nil}, "required"},
		"number":    {map[string]any{"item_id": 1}, "ulid"},
		"malformed": {map[string]any{"item_id": "not-a-ulid"}, "ulid"},
		"unknown":   {map[string]any{"item_id": ids.NewULID()}, "exists"},
		"inactive":  {map[string]any{"item_id": inactive}, "exists"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := h.buy(u, newKey(), c.body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Equal(t, "VALIDATION_FAILED", errCode(t, w))
			f := decode[map[string]any](t, w)["details"].(map[string]any)["fields"].([]any)[0].(map[string]any)
			require.Equal(t, "item_id", f["field"])
			require.Equal(t, c.rule, f["rule"])
		})
	}
	w := h.buy(u, newKey(), "not an object")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	require.EqualValues(t, 100, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.shopOrders(u))
}

// TestFR_AC_4_BannedAndGuest: a guest gets 401 LOGIN_REQUIRED on all three operations; a banned buyer gets 403
// ACCOUNT_BANNED and may still read; a missing Idempotency-Key is 400 IDEMPOTENCY_KEY_REQUIRED. No point moves.
func TestFR_AC_4_BannedAndGuest_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	for _, w := range []*httptest.ResponseRecorder{
		h.do(http.MethodGet, "/api/v1/shop", "", "", nil),
		h.do(http.MethodGet, "/api/v1/shop/orders", "", "", nil),
		h.buy("", newKey(), map[string]any{"item_id": shopItemTheme}),
	} {
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Equal(t, "LOGIN_REQUIRED", errCode(t, w))
	}
	w := h.buy(u, "", map[string]any{"item_id": shopItemTheme})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", errCode(t, w))

	h.deps.Gates.Accounts.(interface{ Ban(string) }).Ban(u)
	w = h.buy(u, newKey(), map[string]any{"item_id": shopItemTheme})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	require.Equal(t, http.StatusOK, h.do(http.MethodGet, "/api/v1/shop", u, "", nil).Code)
	require.Equal(t, http.StatusOK, h.do(http.MethodGet, "/api/v1/shop/orders", u, "", nil).Code)
	require.EqualValues(t, 100, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.shopOrders(u))
}

// TestFR_AC_4_ListShop: the active items, cheapest first, unlimited (no stock field); an inactive item is absent; an
// item without a description shows "".
func TestFR_AC_4_ListShop_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	inactive := h.shopItem("测试商品：不在售", 1, false)
	active := h.shopItem("测试商品：无描述", 1, true)
	t.Cleanup(func() {
		_, _ = h.pool.Exec(context.Background(), `UPDATE shop_items SET is_active = false WHERE id = $1`, active)
	})

	w := h.do(http.MethodGet, "/api/v1/shop", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	items := decode[[]map[string]any](t, w)
	byID := map[string]map[string]any{}
	var prev float64
	for i, it := range items {
		byID[it["id"].(string)] = it
		require.ElementsMatch(t, []string{"id", "name", "description", "price"}, keys(it))
		if i > 0 {
			require.GreaterOrEqual(t, it["price"].(float64), prev, "cheapest first")
		}
		prev = it["price"].(float64)
	}
	require.NotContains(t, byID, inactive)
	require.Equal(t, "", byID[active]["description"])
	require.Equal(t, "头像框：证据猎人", byID[shopItemFrame]["name"])
	require.EqualValues(t, 50, byID[shopItemFrame]["price"])
	require.Contains(t, byID, shopItemTheme)
	require.Contains(t, byID, shopItemBadge)
}

// TestFR_AC_4_ListShopOrders: the caller's own orders, newest first, paged (total, has_more); the price is the one
// paid and item_name the item's name now (CI-O-008 (4)); another user's orders are not listed; bad paging is 400.
func TestFR_AC_4_ListShopOrders_Integration(t *testing.T) {
	h := newHarness(t)
	u, other := h.user(), h.user()
	h.fund(u, 20)
	h.fund(other, 10)
	item := h.shopItem("测试商品：旧名", 10, true)
	t.Cleanup(func() {
		_, _ = h.pool.Exec(context.Background(), `UPDATE shop_items SET is_active = false WHERE id = $1`, item)
	})
	var order []string // oldest first
	for _, it := range []string{shopItemTheme, item, shopItemFrame} {
		w := h.buy(u, newKey(), map[string]any{"item_id": it})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		order = append(order, decode[map[string]any](t, w)["id"].(string)) // created_at: now() of each request's transaction
	}
	require.Equal(t, http.StatusCreated, h.buy(other, newKey(), map[string]any{"item_id": shopItemTheme}).Code)
	_, err := h.pool.Exec(context.Background(), `UPDATE shop_items SET name = '测试商品：新名', price = 99 WHERE id = $1`, item)
	require.NoError(t, err)

	w := h.do(http.MethodGet, "/api/v1/shop/orders?page_size=2", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	p := decode[map[string]any](t, w)
	require.EqualValues(t, 3, p["total"])
	require.Equal(t, true, p["has_more"])
	require.EqualValues(t, 1, p["page"])
	require.EqualValues(t, 2, p["page_size"])
	got := p["items"].([]any)
	require.Len(t, got, 2)
	require.Equal(t, order[2], got[0].(map[string]any)["id"])
	second := got[1].(map[string]any)
	require.Equal(t, order[1], second["id"])
	require.Equal(t, "测试商品：新名", second["item_name"])
	require.EqualValues(t, 10, second["price"], "the price paid, not the price now")

	w = h.do(http.MethodGet, "/api/v1/shop/orders?page=2&page_size=2", u, "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	p = decode[map[string]any](t, w)
	require.Equal(t, false, p["has_more"])
	require.Len(t, p["items"], 1)
	require.Equal(t, order[0], p["items"].([]any)[0].(map[string]any)["id"])

	w = h.do(http.MethodGet, "/api/v1/shop/orders", h.user(), "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	p = decode[map[string]any](t, w)
	require.Empty(t, p["items"])
	require.EqualValues(t, 0, p["total"])

	for _, q := range []string{"page=0", "page_size=51", "page=x"} {
		w = h.do(http.MethodGet, "/api/v1/shop/orders?"+q, u, "", nil)
		require.Equal(t, http.StatusBadRequest, w.Code, q)
		require.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	}
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

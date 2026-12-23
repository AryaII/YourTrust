//go:build integration

package ledger

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

func (h *harness) gatewayPage(order string) *httptest.ResponseRecorder {
	return h.do(http.MethodGet, MockGatewayPath+"/"+order, "", "", nil)
}

func (h *harness) gatewayPay(order string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, MockGatewayPath+"/"+order+"/pay", "", "", nil)
}

// CI-C-004 (1): the page shows the order and a pay button; paying credits the owner through the signed callback;
// paying twice (reload, second tab, second press) credits once.
func TestFR_AC_3_MockGatewayPayCreditsOnce_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	order := h.createTopup(u, 30)

	w := h.gatewayPage(order)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "default-src 'none'")
	body := w.Body.String()
	assert.Contains(t, body, order)
	assert.Contains(t, body, "30 元")
	assert.Contains(t, body, "<dd>300</dd>")
	assert.Contains(t, body, "待支付")
	assert.Contains(t, body, `action="/mock-gateway/topup/`+order+`/pay"`)
	assert.NotContains(t, body, string(testGatewaySecret))
	assert.NotContains(t, body, Signature(testGatewaySecret, order, mockRefPrefix+order, "success"))

	w = h.gatewayPay(order)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, MockGatewayPath+"/"+order, w.Header().Get("Location"))
	require.EqualValues(t, 300, h.balance(u, KindAvailable))

	w = h.gatewayPage(order)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "已支付")
	assert.NotContains(t, w.Body.String(), "<form")

	for i := 0; i < 3; i++ { // paying again: same page, nothing credited
		w = h.gatewayPay(order)
		require.Equal(t, http.StatusSeeOther, w.Code)
	}
	require.EqualValues(t, 300, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "topup:"+order+":credit"))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM outbox_events WHERE event_type='topup.completed' AND aggregate_id=$1`, order))
	var ref string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT gateway_ref FROM topup_orders WHERE id=$1`, order).Scan(&ref))
	assert.Equal(t, mockRefPrefix+order, ref)

	// the order owner sees it paid through the API
	w = h.do(http.MethodGet, "/api/v1/topup/"+order, u, "", nil)
	require.Equal(t, "paid", decode[map[string]any](t, w)["status"])

	// concurrent presses on a fresh order: every one answers 303, one credit
	order2 := h.createTopup(u, 10)
	var wg sync.WaitGroup
	codes := make([]int, 10)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.gatewayPay(order2).Code
		}(i)
	}
	wg.Wait()
	for _, c := range codes {
		require.Equal(t, http.StatusSeeOther, c)
	}
	require.EqualValues(t, 400, h.balance(u, KindAvailable))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "topup:"+order2+":credit"))
	requireLedgerInvariants(t, h.pool)
}

// An order past its close window: the page shows it closed without a button; paying is refused (409) and credits
// nothing. Unknown and malformed ids: 404 page.
func TestFR_AC_3_MockGatewayClosedAndUnknown_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	order := h.createTopup(u, 10)
	h.clk.Advance(31 * time.Minute) // topup.close_minutes = 30; the scan has not run: status is still pending

	w := h.gatewayPage(order)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "已关闭")
	assert.NotContains(t, w.Body.String(), "<form")

	w = h.gatewayPay(order)
	require.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "充值订单已关闭，请重新下单")
	assert.Contains(t, w.Body.String(), "已关闭")
	require.EqualValues(t, 0, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "topup:"+order+":credit"))

	for _, id := range []string{ids.NewULID(), "not-an-id"} {
		w = h.gatewayPage(id)
		assert.Equal(t, http.StatusNotFound, w.Code, id)
		assert.Contains(t, w.Body.String(), "订单不存在")
		w = h.gatewayPay(id)
		assert.Equal(t, http.StatusNotFound, w.Code, id)
	}
}

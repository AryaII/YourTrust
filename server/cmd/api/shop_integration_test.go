//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// TestFR_AC_4_ShopContract_Integration: on the production wiring, listShop, createShopOrder (201, and its replay) and
// listShopOrders answer bodies that match api/openapi.yaml, and the order carries item_name (CI-O-008 (4)).
func TestFR_AC_4_ShopContract_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := loadContract(t)

	buyer := testenv.NewUser(t, pool, "human")
	p := ledger.NewPoster(clk, outbox.ProducerServer)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), buyer, 100))
		return err
	}))
	pair, err := tok.Issue(buyer, "human", 0, time.Hour)
	require.NoError(t, err)

	call := func(method, path, key, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pair.Access)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	matches := func(op string, status int, w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		require.Equal(t, status, w.Code, w.Body.String())
		var raw any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
		schema := c.ids[op].Op.Responses.Status(status).Value.Content["application/json"].Schema.Value
		require.NoError(t, schema.VisitJSON(raw), "%s %d body matches the contract", op, status)
		m, _ := raw.(map[string]any)
		return m
	}

	matches("listShop", http.StatusOK, call(http.MethodGet, "/api/v1/shop", "", ""))
	key := "k-" + ids.NewULID()
	body := `{"item_id":"01SHP000000000000000000002"}`
	o := matches("createShopOrder", http.StatusCreated, call(http.MethodPost, "/api/v1/shop/orders", key, body))
	require.Equal(t, "个人主页主题：深色", o["item_name"])
	again := call(http.MethodPost, "/api/v1/shop/orders", key, body)
	require.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	require.Equal(t, o["id"], matches("createShopOrder", http.StatusCreated, again)["id"])
	page := matches("listShopOrders", http.StatusOK, call(http.MethodGet, "/api/v1/shop/orders", "", ""))
	require.Len(t, page["items"], 1)
}

package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Errors of createShopOrder (FR-AC-4). An unknown or inactive item is a validation error of the body, as createBounty
// does for claim_id (CI-A-032 (2)); the operation declares no 404.
var (
	errShopItemRequired = yterr.Validation("请选择要兑换的商品",
		yterr.FieldError{Field: "item_id", Rule: "required", Message: "请选择要兑换的商品"})
	errShopItemFormat = yterr.Validation("商品编号不正确",
		yterr.FieldError{Field: "item_id", Rule: "ulid", Message: "商品编号不正确"})
	errShopItemMissing = yterr.Validation("商品不存在或已下架",
		yterr.FieldError{Field: "item_id", Rule: "exists", Message: "商品不存在或已下架"})
	errShopInsufficient = yterr.New(http.StatusConflict, oapi.INSUFFICIENTBALANCE, "余额不足")
)

// ShopIdem is shop_orders.idem_key of an order: the buyer's id and the request's Idempotency-Key, joined by '.', as
// TipIdem: a key is scoped to its user (docs/conventions.md §6) while the column is unique over all users.
func ShopIdem(userID, idempotencyKey string) string { return userID + "." + idempotencyKey }

// ShopItems is listShop: the active items, cheapest first. Items are unlimited (PRD FR-AC-4): no stock.
func (s *Service) ShopItems(ctx context.Context) ([]oapi.ShopItem, error) {
	rows, err := ledgerdb.New(s.Pool).ListActiveShopItems(ctx)
	if err != nil {
		return nil, fmt.Errorf("shop items: %w", err)
	}
	out := make([]oapi.ShopItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, oapi.ShopItem{Id: r.ID, Name: r.Name, Description: r.Description, Price: oapi.Points(r.Price)})
	}
	return out, nil
}

// ShopOrder is createShopOrder inside tx (the transaction of the Idempotency-Key flow): one shop_orders row and
// P-SHOP (user.available → platform_income, the item's price now), in one transaction, so an order never exists
// without its posting (docs/state-machines.md §5).
//
// Checks run in this order: item_id missing (400 required) or not a ULID (400 ulid), then the key (an order already made under it replays, the same
// key for another item is 422 IDEMPOTENCY_KEY_REUSED, CI-A-032 (1)), then the item (unknown or inactive → 400
// exists), then the balance (409 INSUFFICIENT_BALANCE with required/available; nothing is written, the order insert
// rolls back with the transaction).
//
// The Idempotency-Key flow already replays a repeated request; when its stored response is gone (kept 7 days), the
// unique shop_orders.idem_key still finds the first order, so one click never buys twice ("重复点击只生成一单"). That
// late retry answers 201 with the first order, without Idempotent-Replayed, even if the item was withdrawn since.
func (s *Service) ShopOrder(ctx context.Context, tx pgx.Tx, userID, idemKey string, rawItemID json.RawMessage) (oapi.ShopOrder, error) {
	if len(rawItemID) == 0 || string(rawItemID) == "null" {
		return oapi.ShopOrder{}, errShopItemRequired
	}
	itemID, ok := jsonx.String(rawItemID)
	if !ok || !ids.ValidULID(itemID) {
		return oapi.ShopOrder{}, errShopItemFormat
	}
	q := ledgerdb.New(tx)
	idem := ShopIdem(userID, idemKey)
	if o, found, err := sameShopOrder(ctx, q, idem, itemID); err != nil || found {
		return o, err
	}
	item, err := q.GetActiveShopItem(ctx, itemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.ShopOrder{}, errShopItemMissing
	}
	if err != nil {
		return oapi.ShopOrder{}, fmt.Errorf("shop item %s: %w", itemID, err)
	}
	row, err := q.InsertShopOrder(ctx, ledgerdb.InsertShopOrderParams{
		ID: ids.NewULID(), UserID: userID, ItemID: item.ID, Price: item.Price, IdemKey: idem,
	})
	if errors.Is(err, pgx.ErrNoRows) { // the same key won a race since sameShopOrder: replay it, or 422
		o, found, err := sameShopOrder(ctx, q, idem, itemID)
		if err == nil && !found {
			err = fmt.Errorf("shop order %s: conflict without a row", idem)
		}
		return o, err
	}
	if err != nil {
		return oapi.ShopOrder{}, fmt.Errorf("insert shop order: %w", err)
	}

	res, err := s.Poster.Post(ctx, tx, ShopPosting(row.ID, userID, item.Price))
	var nf *InsufficientFundsError
	if errors.As(err, &nf) {
		return oapi.ShopOrder{}, errShopInsufficient.WithDetails(map[string]int64{"required": nf.Required, "available": nf.Balance})
	}
	if err != nil {
		return oapi.ShopOrder{}, err
	}
	if _, err := q.SetShopOrderTxn(ctx, ledgerdb.SetShopOrderTxnParams{ID: row.ID, TxnID: &res.TxnID}); err != nil {
		return oapi.ShopOrder{}, fmt.Errorf("shop order txn: %w", err)
	}
	return shopOrderView(row.ID, item.ID, item.Name, item.Price, row.CreatedAt), nil
}

// sameShopOrder looks up the order of idem: none → found false; the same item → that order (a replay); another item
// → 422 IDEMPOTENCY_KEY_REUSED.
func sameShopOrder(ctx context.Context, q *ledgerdb.Queries, idem, itemID string) (oapi.ShopOrder, bool, error) {
	prev, err := q.GetShopOrderByIdemKey(ctx, idem)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.ShopOrder{}, false, nil
	}
	if err != nil {
		return oapi.ShopOrder{}, false, fmt.Errorf("shop order %s: %w", idem, err)
	}
	if prev.ItemID != itemID {
		return oapi.ShopOrder{}, false, idempotency.ErrKeyReused
	}
	return shopOrderView(prev.ID, prev.ItemID, prev.ItemName, prev.Price, prev.CreatedAt), true, nil
}

func shopOrderView(id, itemID, itemName string, price int64, createdAt time.Time) oapi.ShopOrder {
	return oapi.ShopOrder{Id: id, ItemId: itemID, ItemName: &itemName, Price: oapi.Points(price), CreatedAt: createdAt.UTC()}
}

// ShopOrders is listShopOrders: the caller's orders, newest first, with the item's name now (CI-O-008 (4)).
func (s *Service) ShopOrders(ctx context.Context, userID string, page, size int) (oapi.ShopOrderPage, error) {
	if page < 1 || page > maxPage || size < 1 || size > maxPageSize {
		return oapi.ShopOrderPage{}, fmt.Errorf("paging out of range: page %d size %d", page, size)
	}
	q := ledgerdb.New(s.Pool)
	total, err := q.CountUserShopOrders(ctx, userID)
	if err != nil {
		return oapi.ShopOrderPage{}, fmt.Errorf("count shop orders: %w", err)
	}
	rows, err := q.ListUserShopOrders(ctx, ledgerdb.ListUserShopOrdersParams{
		UserID: userID, Lim: int32(size), Off: (int32(page) - 1) * int32(size), //nolint:gosec // page <= maxPage, checked above
	})
	if err != nil {
		return oapi.ShopOrderPage{}, fmt.Errorf("list shop orders: %w", err)
	}
	items := make([]oapi.ShopOrder, 0, len(rows))
	for _, r := range rows {
		items = append(items, shopOrderView(r.ID, r.ItemID, r.ItemName, r.Price, r.CreatedAt))
	}
	t, more := int(total), int64(page*size) < total
	return oapi.ShopOrderPage{Items: items, Page: &page, PageSize: &size, Total: &t, HasMore: &more}, nil
}

// listShop: GET /shop.
func (h *handlers) listShop(c *gin.Context) {
	items, err := h.svc.ShopItems(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

// listShopOrders: GET /shop/orders.
func (h *handlers) listShopOrders(c *gin.Context) {
	page, size, err := paging(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	p, err := h.svc.ShopOrders(c.Request.Context(), userID(c), page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// createShopOrder: POST /shop/orders (x-idempotent). No config_params are read, so nothing has to be read before
// the transaction opens (AGENTS.md §8).
func (h *handlers) createShopOrder(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	uid, key := userID(c), c.GetHeader(idempotency.HeaderKey)
	h.idem.Handle(c, uid, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		var req map[string]json.RawMessage
		if err := json.Unmarshal(body, &req); err != nil {
			return 0, nil, badJSON()
		}
		o, err := h.svc.ShopOrder(ctx, tx, uid, key, req["item_id"])
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, o, nil
	})
}

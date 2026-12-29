package ledger

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// maxBody bounds request bodies of this module.
const maxBody = 16 << 10

type handlers struct {
	svc  *Service
	idem *idempotency.Service
}

// routes mounts the handlers. The user writes, createTopup, tipEvidence and createShopOrder, use g.Active() (banned → 403
// ACCOUNT_BANNED, nothing written); reads use g.Required() and do not check bans (CI-A-002 (4)).
func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	authed, active := g.Required(), g.Active()
	r.API.POST("/topup", active, h.createTopup)
	r.API.GET("/topup/:order_id", authed, h.getTopup)
	r.API.POST("/topup/:order_id/callback", h.topupCallback) // security: [] — authenticated by the HMAC signature
	r.API.GET("/wallet", authed, h.getWallet)
	r.API.GET("/wallet/ledger", authed, h.listLedger)
	r.API.POST("/evidences/:evidence_id/tips", active, h.tipEvidence)
	r.API.GET("/shop", authed, h.listShop)
	r.API.GET("/shop/orders", authed, h.listShopOrders)
	r.API.POST("/shop/orders", active, h.createShopOrder)
}

func userID(c *gin.Context) string {
	p, _ := auth.FromContext(c.Request.Context())
	return p.UserID
}

func badJSON() *yterr.Error {
	return yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
}

// createTopup: POST /topup (x-idempotent). E42 → 400 VALIDATION_FAILED, no order.
func (h *handlers) createTopup(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	uid := userID(c)
	// config_params are read before the transaction opens: inside it, a cache miss would take a second pool
	// connection while this request already holds one.
	cfg, err := h.svc.TopupConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.idem.Handle(c, uid, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		var req map[string]json.RawMessage
		if err := json.Unmarshal(body, &req); err != nil {
			return 0, nil, badJSON()
		}
		o, err := h.svc.CreateTopup(ctx, tx, cfg, uid, string(req["amount_cny"]))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, o, nil
	})
}

func (h *handlers) getTopup(c *gin.Context) {
	o, err := h.svc.GetTopup(c.Request.Context(), userID(c), c.Param("order_id"))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, o)
}

// topupCallback: POST /topup/{order_id}/callback. Idempotent on the order id (E43).
func (h *handlers) topupCallback(c *gin.Context) {
	var cb oapi.TopupCallback
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err := dec.Decode(&cb); err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	o, err := h.svc.Callback(c.Request.Context(), c.Param("order_id"), cb)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, o)
}

func (h *handlers) getWallet(c *gin.Context) {
	w, err := h.svc.Wallet(c.Request.Context(), userID(c))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, w)
}

func (h *handlers) listLedger(c *gin.Context) {
	page, size, err := paging(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	p, err := h.svc.ListLedger(c.Request.Context(), userID(c), page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// paging reads page (>= 1, default 1) and page_size (1–50, default 20) (docs/conventions.md §5).
func paging(c *gin.Context) (page, size int, err error) {
	page, size = 1, 20
	var fields []yterr.FieldError
	if s, ok := c.GetQuery("page"); ok {
		if n, e := strconv.Atoi(s); e == nil && n >= 1 && n <= maxPage {
			page = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		}
	}
	if s, ok := c.GetQuery("page_size"); ok {
		if n, e := strconv.Atoi(s); e == nil && n >= 1 && n <= maxPageSize {
			size = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page_size", Rule: "range_1_50", Message: "每页条数须为 1 到 50"})
		}
	}
	if len(fields) > 0 {
		return 0, 0, yterr.Validation("分页参数不正确", fields...)
	}
	return page, size, nil
}

package claim

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// maxBody bounds createClaim bodies (title 120 characters, source_url 2048).
const maxBody = 16 << 10

type handlers struct {
	svc  *Service
	idem *idempotency.Service
}

func (h *handlers) routes(r *httpx.Routes, v auth.Verifier) {
	r.API.GET("/claims", h.searchClaims) // security: [{}, bearerAuth] — guests may search (FR-AC-8)
	r.API.POST("/claims", auth.Required(v), h.createClaim)
}

const depthMsg = "最多只能翻到第 10000 条结果，请换个关键词或加筛选"

func isDigits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// parseSearch validates the query string of searchClaims.
func parseSearch(c *gin.Context) (SearchQuery, error) {
	q := SearchQuery{Page: 1, PageSize: DefaultPageSize}
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	kw := strings.TrimSpace(c.Query("q"))
	switch {
	case !utf8.ValidString(kw) || hasControl(kw):
		bad("q", "charset", "关键词不能包含控制字符")
	case utf8.RuneCountInString(kw) > QueryMax:
		bad("q", "max_length", "关键词不能超过 100 个字")
	default:
		q.Q = kw
	}
	if d, ok := c.GetQuery("domain"); ok {
		if !Domains[d] {
			bad("domain", "enum", "领域不正确")
		} else {
			q.Domain = &d
		}
	}
	if s, ok := c.GetQuery("page"); ok {
		n, err := strconv.Atoi(s)
		switch {
		case err != nil && !isDigits(s), err == nil && n < 1:
			bad("page", "min_1", "页码须为正整数")
		case err != nil || n > MaxSearchDepth: // digits too large for int, or beyond the depth cap
			bad("page", "max_depth", depthMsg)
		default:
			q.Page = n
		}
	}
	if s, ok := c.GetQuery("page_size"); ok {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= MaxPageSize {
			q.PageSize = n
		} else {
			bad("page_size", "range_1_50", "每页条数须为 1 到 50")
		}
	}
	if len(fields) == 0 && q.Page*q.PageSize > MaxSearchDepth {
		bad("page", "max_depth", depthMsg)
	}
	if len(fields) > 0 {
		return SearchQuery{}, yterr.Validation("搜索参数不正确", fields...)
	}
	return q, nil
}

// searchClaims: GET /claims → 200 ClaimPage. Guests allowed; the result does not depend on the caller.
func (h *handlers) searchClaims(c *gin.Context) {
	q, err := parseSearch(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	ctx := c.Request.Context()
	if q.Q != "" {
		cfg, err := h.svc.LoadSearchConfig(ctx)
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		q.Threshold = cfg.Threshold
	}
	res, err := h.svc.Search.Search(ctx, q)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	items := res.Items
	if items == nil {
		items = []oapi.ClaimSummary{}
	}
	total := int(res.Total)
	c.JSON(http.StatusOK, oapi.ClaimPage{
		Items: items, Page: q.Page, PageSize: q.PageSize, Total: &total,
		HasMore: hasMore(q.Page, q.PageSize, res.Total),
	})
}

// hasMore: the next page must exist and be reachable (beyond MaxSearchDepth it would answer 400).
func hasMore(page, size int, total int64) bool {
	return int64(page*size) < total && (page+1)*size <= MaxSearchDepth
}

// createClaim: POST /claims (x-idempotent) → 201 ClaimDetail. The body is validated inside the idempotency run, so a
// replay returns the stored 201.
func (h *handlers) createClaim(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody+1) // one byte more, to tell "too large" from "invalid"
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	if len(body) > maxBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	// config_params are read before the transaction opens (AGENTS.md §8: no second pool connection inside it).
	cfg, err := h.svc.LoadCreateConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		in, err := ParseCreate(cfg, body)
		if err != nil {
			return 0, nil, err
		}
		d, err := h.svc.Create(ctx, tx, p.UserID, in, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, d, nil
	})
}

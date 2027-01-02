package moderation

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/moderation/moderationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// 我的工单 (FR-MD-3, FR-MD-6): the caller's tickets with their stage (submitted → ai_screening → human_review →
// resolved → closed), status and times: the tickets they created and the report tickets their reports joined.

const (
	defaultPageSize = 20
	maxPageSize     = 50
	maxDepth        = 10000 // page × page_size: an OFFSET cannot be made arbitrarily large
)

// ListMine is listMyTickets: the caller's tickets newest first. The page and the total are read on one read-only
// REPEATABLE READ transaction, so they agree.
func (s *Service) ListMine(ctx context.Context, userID string, page, size int) (oapi.TicketPage, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return oapi.TicketPage{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := moderationdb.New(tx)
	off, lim := int32((page-1)*size), int32(size+1) //nolint:gosec // ≤ maxDepth, checked by the handler; one more row tells has_more
	rows, err := q.ListMyTickets(ctx, moderationdb.ListMyTicketsParams{UserID: userID, Off: off, Lim: lim})
	if err != nil {
		return oapi.TicketPage{}, fmt.Errorf("list my tickets: %w", err)
	}
	total, err := q.CountMyTickets(ctx, &userID)
	if err != nil {
		return oapi.TicketPage{}, fmt.Errorf("count my tickets: %w", err)
	}
	out := oapi.TicketPage{Page: page, PageSize: size, Items: make([]oapi.TicketView, 0, size), HasMore: len(rows) > size}
	for i, r := range rows {
		if i == size {
			break
		}
		tt := ""
		if r.TargetType != nil {
			tt = *r.TargetType
		}
		out.Items = append(out.Items, ticketView(ticketRow{ID: r.ID, Kind: r.Kind, Stage: r.Stage, Status: r.Status,
			Resolution: r.Resolution, DueAt: r.DueAt, CreatedAt: r.CreatedAt}, tt, r.MyCategory))
	}
	t := int(total)
	out.Total = &t
	return out, nil
}

// listMyTickets: GET /tickets/mine → 200 TicketPage.
func (h *handlers) listMyTickets(c *gin.Context) {
	var fields []yterr.FieldError
	page, size := 1, defaultPageSize
	if s, ok := c.GetQuery("page"); ok {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= maxDepth {
			page = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		}
	}
	if s, ok := c.GetQuery("page_size"); ok {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= maxPageSize {
			size = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page_size", Rule: "range_1_50", Message: "每页条数须为 1 到 50"})
		}
	}
	if len(fields) == 0 && page*size > maxDepth {
		fields = append(fields, yterr.FieldError{Field: "page", Rule: "max_depth", Message: "最多翻到第 10000 条"})
	}
	if len(fields) > 0 {
		httpx.WriteError(c, yterr.Validation("查询参数不正确", fields...))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	out, err := h.svc.ListMine(c.Request.Context(), p.UserID, page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, out)
}

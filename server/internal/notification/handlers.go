package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/notification/notificationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

const (
	defaultPageSize = 20
	maxPageSize     = 50
	maxDepth        = 10000 // page × page_size: an OFFSET cannot be made arbitrarily large
	maxMarkIDs      = 100   // MarkReadRequest.ids maxItems
	maxBody         = 8 << 10
)

// Service reads and marks the caller's notifications.
type Service struct {
	Pool  *pgxpool.Pool
	Clock clock.Clock
}

// List is listNotifications: the caller's rows, newest first, unread ones only when unreadOnly. The page and the
// total are read on one read-only REPEATABLE READ transaction, so they agree.
func (s *Service) List(ctx context.Context, userID string, unreadOnly bool, page, size int) (oapi.NotificationPage, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return oapi.NotificationPage{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := notificationdb.New(tx)
	off, lim := int32((page-1)*size), int32(size+1) //nolint:gosec // ≤ maxDepth, checked by the handler; one more row tells has_more
	var rows []notificationdb.ListNotificationsRow
	var total int64
	if unreadOnly {
		var ur []notificationdb.ListUnreadNotificationsRow
		if ur, err = q.ListUnreadNotifications(ctx, notificationdb.ListUnreadNotificationsParams{UserID: userID, Off: off, Lim: lim}); err == nil {
			for _, r := range ur {
				rows = append(rows, notificationdb.ListNotificationsRow(r))
			}
			total, err = q.CountUnreadNotifications(ctx, userID)
		}
	} else {
		if rows, err = q.ListNotifications(ctx, notificationdb.ListNotificationsParams{UserID: userID, Off: off, Lim: lim}); err == nil {
			total, err = q.CountNotifications(ctx, userID)
		}
	}
	if err != nil {
		return oapi.NotificationPage{}, fmt.Errorf("list notifications: %w", err)
	}
	out := oapi.NotificationPage{Page: page, PageSize: size, Items: make([]oapi.Notification, 0, size), HasMore: len(rows) > size}
	for i, r := range rows {
		if i == size {
			break
		}
		out.Items = append(out.Items, toAPI(r.ID, r.Type, r.Payload, r.ReadAt, r.CreatedAt))
	}
	t := int(total)
	out.Total = &t
	return out, nil
}

// MarkRead is markNotificationsRead: the caller's unread rows among ids, or all of them; another user's id or an
// unknown one is ignored, a row already read keeps its read_at. Idempotent by its effect.
func (s *Service) MarkRead(ctx context.Context, userID string, ids []string, all bool) error {
	q := notificationdb.New(s.Pool)
	now := s.Clock.Now()
	var err error
	if all {
		_, err = q.MarkAllNotificationsRead(ctx, notificationdb.MarkAllNotificationsReadParams{UserID: userID, Now: &now})
	} else {
		_, err = q.MarkNotificationsRead(ctx, notificationdb.MarkNotificationsReadParams{UserID: userID, Ids: ids, Now: &now})
	}
	if err != nil {
		return fmt.Errorf("mark notifications read: %w", err)
	}
	return nil
}

type handlers struct{ svc *Service }

// list: GET /notifications → 200 NotificationPage.
func (h *handlers) list(c *gin.Context) {
	var fields []yterr.FieldError
	unread := false
	if s, ok := c.GetQuery("unread_only"); ok {
		switch s {
		case "true":
			unread = true
		case "false":
		default:
			fields = append(fields, yterr.FieldError{Field: "unread_only", Rule: "boolean", Message: "unread_only 须为 true 或 false"})
		}
	}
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
	out, err := h.svc.List(c.Request.Context(), p.UserID, unread, page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, out)
}

// markRead: POST /notifications/read → 200 Ok. Body MarkReadRequest: ids (1–100 ULIDs) or all=true; neither is 400.
func (h *handlers) markRead(c *gin.Context) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err != nil {
		httpx.WriteError(c, bodyError("请求体过大或无法读取"))
		return
	}
	ids, all, err := parseMarkRead(raw)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	if err := h.svc.MarkRead(c.Request.Context(), p.UserID, ids, all); err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, oapi.Ok{Ok: true})
}

func bodyError(msg string) *yterr.Error {
	return yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: msg})
}

// parseMarkRead reads MarkReadRequest. all=true marks everything (ids are then ignored); otherwise ids must hold 1 to
// 100 ULIDs (duplicates are fine).
func parseMarkRead(raw []byte) ([]string, bool, error) {
	var req struct {
		IDs *[]string `json:"ids"`
		All *bool     `json:"all"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return nil, false, yterr.Validation("请求格式不正确", yterr.FieldError{Field: te.Field, Rule: "type", Message: "字段类型不正确"})
		}
		return nil, false, bodyError("请求体不是合法的 JSON 对象")
	}
	if req.All != nil && *req.All {
		return nil, true, nil
	}
	if req.IDs == nil || len(*req.IDs) == 0 {
		return nil, false, yterr.Validation("请指定要标为已读的通知", yterr.FieldError{Field: "ids", Rule: "required", Message: "须提供 ids，或 all 为 true"})
	}
	if len(*req.IDs) > maxMarkIDs {
		return nil, false, yterr.Validation("一次最多标记 100 条", yterr.FieldError{Field: "ids", Rule: "max_100", Message: "ids 最多 100 个"})
	}
	for i, id := range *req.IDs {
		if !ids.ValidULID(id) {
			return nil, false, yterr.Validation("通知编号不正确", yterr.FieldError{Field: "ids[" + strconv.Itoa(i) + "]", Rule: "ulid", Message: "不是合法的编号"})
		}
	}
	return *req.IDs, false, nil
}

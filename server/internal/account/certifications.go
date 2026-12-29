package account

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Paging of this module's lists (conventions §5): page ≥ 1, page_size 1–50 (default 20), page × page_size ≤ 10 000.
const (
	defaultPageSize = 20
	maxPageSize     = 50
	maxDepth        = 10000
)

// MyCertifications is listMyCertifications (FR-AC-2, CI-C-016 (6)): userID's certification requests in every status,
// newest first. The page and the total come from one read-only snapshot, so the total matches the rows. Material keys
// and the encrypted detail are never read here (moderators only).
func (s *Service) MyCertifications(ctx context.Context, userID string, page, size int) (oapi.CertificationPage, error) {
	out := oapi.CertificationPage{Page: page, PageSize: size, Items: []oapi.Certification{}}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return oapi.CertificationPage{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := accountdb.New(tx)
	total, err := q.CountMyCertifications(ctx, userID)
	if err != nil {
		return oapi.CertificationPage{}, fmt.Errorf("count my certifications: %w", err)
	}
	rows, err := q.ListMyCertifications(ctx, accountdb.ListMyCertificationsParams{
		UserID: userID, Lim: int32(size), Off: int32((page - 1) * size), //nolint:gosec // bounded by parsePage
	})
	if err != nil {
		return oapi.CertificationPage{}, fmt.Errorf("list my certifications: %w", err)
	}
	for _, r := range rows {
		c := oapi.Certification{Id: r.ID, Type: r.Type, Status: oapi.CertificationStatus(r.Status), CreatedAt: r.CreatedAt.UTC()}
		if r.Domain != "" { // real_name and media have none
			d := oapi.Domain(r.Domain)
			c.Domain = &d
		}
		out.Items = append(out.Items, c)
	}
	out.Total = int(total)
	return out, nil
}

// listMyCertifications: GET /certifications → 200 CertificationPage. Guests 401; a banned user may read.
func (h *handlers) listMyCertifications(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	page, size, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	out, err := h.svc.MyCertifications(c.Request.Context(), p.UserID, page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, out)
}

// parsePage validates page and page_size (conventions §5); a bad value is 400 VALIDATION_FAILED.
func parsePage(c *gin.Context) (page, size int, err error) {
	page, size = 1, defaultPageSize
	var fields []yterr.FieldError
	if s, ok := c.GetQuery("page"); ok {
		n, e := strconv.Atoi(s)
		switch {
		case e == nil && n > maxDepth:
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "max_depth", Message: "页码过大"})
		case e != nil || n < 1:
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		default:
			page = n
		}
	}
	if s, ok := c.GetQuery("page_size"); ok {
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 || n > maxPageSize {
			fields = append(fields, yterr.FieldError{Field: "page_size", Rule: "range_1_50", Message: "每页条数须为 1 到 50"})
		} else {
			size = n
		}
	}
	if len(fields) == 0 && page*size > maxDepth {
		fields = append(fields, yterr.FieldError{Field: "page", Rule: "max_depth", Message: "页码过大"})
	}
	if len(fields) > 0 {
		return 0, 0, yterr.Validation("分页参数不正确", fields...)
	}
	return page, size, nil
}

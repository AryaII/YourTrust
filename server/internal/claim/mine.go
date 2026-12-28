package claim

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// MyClaims lists userID's own claims, folded ones included (the author sees them, as getClaim shows them to the
// author), newest first (listMyClaims, FR-AC-7, CI-B-025 (1)). The page and the total come from one read-only
// snapshot, so the total matches the rows.
func (s *Service) MyClaims(ctx context.Context, userID string, pq PageQuery) (oapi.ClaimPage, error) {
	page := oapi.ClaimPage{Page: pq.Page, PageSize: pq.PageSize, Items: []oapi.ClaimSummary{}}
	var total int64
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		q := claimdb.New(tx)
		var err error
		if total, err = q.CountMyClaims(ctx, userID); err != nil {
			return fmt.Errorf("count my claims: %w", err)
		}
		rows, err := q.ListMyClaims(ctx, claimdb.ListMyClaimsParams{
			CreatorID: userID, Lim: int32(pq.PageSize), Off: int32((pq.Page - 1) * pq.PageSize), //nolint:gosec // bounded by parsePage
		})
		if err != nil {
			return fmt.Errorf("list my claims: %w", err)
		}
		for _, r := range rows {
			page.Items = append(page.Items, summary(claimdb.InsertClaimRow(r)))
		}
		return nil
	})
	if err != nil {
		return oapi.ClaimPage{}, err
	}
	n := int(total)
	page.Total = &n
	page.HasMore = hasMore(pq.Page, pq.PageSize, total)
	return page, nil
}

// listMyClaims: GET /me/claims → 200 ClaimPage, the caller's own claims newest first. Guests 401 LOGIN_REQUIRED.
// The like and credibility counts are filled after the read transaction has ended (AGENTS.md §8), as searchClaims
// does.
func (h *handlers) listMyClaims(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	pq, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	ctx := c.Request.Context()
	page, err := h.svc.MyClaims(ctx, p.UserID, pq)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if err := h.svc.counts().Fill(ctx, page.Items); err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, page)
}

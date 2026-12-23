package vote

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// maxBody bounds castVote bodies ({"kind":"credibility","value":"not_credible"} is 45 bytes).
const maxBody = 1 << 10

type handlers struct {
	svc   *Service
	pool  *pgxpool.Pool
	idem  *idempotency.Service
	pages ClaimPages // drops the cached claim page after a committed vote change
}

func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	r.API.POST("/claims/:claim_id/votes", g.Active(), h.castVote)
	r.API.DELETE("/claims/:claim_id/votes/like", g.Active(), h.removeLike)
}

func badBody(msg string) *yterr.Error {
	return yterr.Validation(msg, yterr.FieldError{Field: "body", Rule: "json", Message: msg})
}

// castVote: POST /claims/{claim_id}/votes (x-idempotent) → 200 MyVotes. Everything that needs no database runs
// before the idempotency run: the AI-account refusal (architecture 10: the server refuses kind=ai on vote endpoints,
// not the prompt), the path id and the body.
func (h *handlers) castVote(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	if p.Kind == "ai" {
		httpx.WriteError(c, errAIAccount)
		return
	}
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, yterr.Validation("说法编号不正确", yterr.FieldError{Field: "claim_id", Rule: "ulid", Message: "说法编号不正确"}))
		return
	}
	body, err := idempotency.ReadBody(c, maxBody+1)
	if err != nil {
		httpx.WriteError(c, badBody("请求格式不正确"))
		return
	}
	if len(body) > maxBody {
		httpx.WriteError(c, badBody("请求内容过长"))
		return
	}
	req, err := ParseRequest(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	// idempotency.Run rather than Handle: the cached claim page must be dropped after the commit and before the answer,
	// so the voter's next getClaim shows the new vote (FR-CL-4, NFR-CACHE).
	key := c.GetHeader(idempotency.HeaderKey)
	if !idempotency.ValidKey(key) {
		httpx.WriteError(c, idempotency.ErrKeyRequired)
		return
	}
	hash, err := idempotency.RequestHash(c.Request.Method, c.Request.URL.Path, body)
	if err != nil { // the same error as idempotency.Handle
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	ctx := c.Request.Context()
	resp, err := h.idem.Run(ctx, idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		m, err := h.svc.Cast(ctx, tx, claimID, p.UserID, req, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, m, nil
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	// Also on a replay: the first attempt may have committed and then died before its Forget; the retry heals it.
	h.pages.Forget(ctx, claimID)
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
	}
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}

// removeLike: DELETE /claims/{claim_id}/votes/like → 200 MyVotes. Not x-idempotent (no key): deleting twice leaves
// the same state. The contract has no 400 here, so a malformed id is 404 like an unknown one.
func (h *handlers) removeLike(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	var m oapi.MyVotes
	err := db.InTx(c.Request.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		m, err = h.svc.RemoveLike(c.Request.Context(), tx, claimID, p.UserID)
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.pages.Forget(c.Request.Context(), claimID) // also when nothing was deleted: one cheap MULTI, no stale page left
	c.JSON(http.StatusOK, m)
}

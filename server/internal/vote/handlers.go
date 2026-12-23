package vote

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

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
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// maxBody bounds castVote bodies ({"kind":"credibility","value":"not_credible"} is 45 bytes).
const maxBody = 1 << 10

type handlers struct {
	svc   *Service
	pool  *pgxpool.Pool
	idem  *idempotency.Service
	pages ClaimPages  // drops the cached claim page after a committed vote change
	limit RateLimiter // nil: no per-user vote limit (module tests)
	param intParams   // ratelimit.vote_per_user_per_minute; params.Reader in production
}

// intParams reads an integer config_params value (params.Reader).
type intParams interface {
	Int(ctx context.Context, key string) (int64, error)
}

var _ intParams = (*params.Reader)(nil)

// VotePerMinuteKey is the config_params key of the castVote limit per user (migration 0006, CI-B-011 (1)).
const VotePerMinuteKey = "ratelimit.vote_per_user_per_minute"

// votePerMinute reads ratelimit.vote_per_user_per_minute; 0 when no limiter is wired (module tests). It runs before
// the idempotency transaction: a params cache miss takes a pool connection (AGENTS.md §8).
func (h *handlers) votePerMinute(ctx context.Context) (int64, error) {
	if h.limit == nil {
		return 0, nil
	}
	n, err := h.param.Int(ctx, VotePerMinuteKey)
	if err == nil && n < 1 {
		err = fmt.Errorf("config_params %q must be positive, got %d", VotePerMinuteKey, n)
	}
	return n, err
}

// allow applies the per-user castVote limit of n per minute (n = 0: none): nil, or 429 RATE_LIMITED with Retry-After.
// castVote calls it first inside the idempotency function, so only a request that really executes counts: a replay of
// a stored answer and a duplicate still in progress never use quota and never turn into a 429 (replay → same result),
// and a refusal rolls the key back, so a retry with the same key runs again. The limiter bounds its Redis wait
// (claim.Limiter, 200 ms), so the open transaction is not held by a slow Redis.
func (h *handlers) allow(ctx context.Context, userID string, n int64) error {
	if n == 0 {
		return nil
	}
	if ok, wait := h.limit.Allow(ctx, "vote", userID, n, time.Minute); !ok {
		return yterr.ErrRateLimited.WithHeader("Retry-After", retryAfter(wait))
	}
	return nil
}

// retryAfter is the Retry-After value for a wait: whole seconds, rounded up, at least 1.
func retryAfter(wait time.Duration) string {
	return strconv.FormatInt(max(int64(math.Ceil(wait.Seconds())), 1), 10)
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
	perMinute, err := h.votePerMinute(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	resp, err := h.idem.Run(ctx, idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if err := h.allow(ctx, p.UserID, perMinute); err != nil {
			return 0, nil, err
		}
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

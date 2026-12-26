package review

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// maxBody bounds voteReview bodies (a reason of 500 characters of up to 4 UTF-8 bytes, JSON-escaped).
const maxBody = 8 << 10

// Reason length in characters (ReviewVoteRequest.reason: minLength 10, maxLength 500), after trimming.
const (
	MinReason = 10
	MaxReason = 500
)

// Paging of listAssignedReviews (docs/conventions.md §5).
const (
	defaultPageSize = 20
	maxPageSize     = 50
	maxDepth        = 10000
)

// closedWindow is how far back status=closed looks (ReviewTask: panels that closed in the last 7 days).
const closedWindow = 7 * 24 * time.Hour

type handlers struct {
	svc  *Service
	idem *idempotency.Service
	sums Summaries
}

func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	r.API.GET("/reviews/assigned", g.Required(), h.listAssignedReviews)
	r.API.POST("/reviews/:review_id/vote", g.Active(), h.voteReview)
	r.API.GET("/claims/:claim_id/reviews", g.Optional(), h.listClaimReviews)
}

// listClaimReviews: GET /claims/{claim_id}/reviews → 200 ClaimReviews (FR-RV-2). Guests may read it; the closed panels
// of the claim with their signed reasons, never an open panel's votes (Service.ClaimReviews). A claim the caller may
// not see by getClaim's rule is 404.
func (h *handlers) listClaimReviews(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, fieldError("claim_id", "ulid", "说法编号不正确"))
		return
	}
	var viewer string
	if p, ok := auth.FromContext(c.Request.Context()); ok {
		viewer = p.UserID
	}
	out, err := h.svc.ClaimReviews(c.Request.Context(), claimID, viewer)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func fieldError(field, rule, msg string) *yterr.Error {
	return yterr.Validation(msg, yterr.FieldError{Field: field, Rule: rule, Message: msg})
}

// ParseVote validates a ReviewVoteRequest body: a JSON object with decision (supported, refuted or insufficient) and
// reason (10–500 characters after trimming, no control characters other than line breaks).
func ParseVote(body []byte) (VoteInput, error) {
	var req struct {
		Decision *string `json:"decision"`
		Reason   *string `json:"reason"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil || dec.More() {
		return VoteInput{}, fieldError("body", "json", "请求体不是合法的 JSON 对象")
	}
	var in VoteInput
	if req.Decision == nil {
		return VoteInput{}, fieldError("decision", "required", "请选择评审结论")
	}
	switch *req.Decision {
	case DecisionSupported, DecisionRefuted, DecisionInsufficient:
		in.Decision = *req.Decision
	default:
		return VoteInput{}, fieldError("decision", "enum", "评审结论只能是 有证据支持、被反驳 或 证据不足")
	}
	if req.Reason == nil {
		return VoteInput{}, fieldError("reason", "required", "请填写评审理由")
	}
	reason := strings.TrimSpace(*req.Reason)
	if !utf8.ValidString(reason) || hasControl(reason) {
		return VoteInput{}, fieldError("reason", "text", "评审理由含有不支持的字符")
	}
	if n := utf8.RuneCountInString(reason); n < MinReason || n > MaxReason {
		return VoteInput{}, fieldError("reason", "length_10_500", "评审理由须为 10 到 500 个字")
	}
	in.Reason = reason
	return in, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
	}
	return false
}

// voteReview: POST /reviews/{review_id}/vote (x-idempotent) → 200 Ok. The reviewer of the task only; the AI account
// never reviews (users.kind = ai can never be a reviewer, ck_users_ai_roles), so it gets 403 before anything is read.
func (h *handlers) voteReview(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	if p.Kind == "ai" {
		httpx.WriteError(c, errForbidden)
		return
	}
	reviewID := c.Param("review_id")
	if !ids.ValidULID(reviewID) {
		httpx.WriteError(c, fieldError("review_id", "ulid", "评审任务编号不正确"))
		return
	}
	body, err := idempotency.ReadBody(c, maxBody+1)
	if err != nil || len(body) > maxBody {
		httpx.WriteError(c, fieldError("body", "size", "请求内容过长"))
		return
	}
	in, err := ParseVote(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	key := c.GetHeader(idempotency.HeaderKey)
	if !idempotency.ValidKey(key) {
		httpx.WriteError(c, idempotency.ErrKeyRequired)
		return
	}
	hash, err := idempotency.RequestHash(c.Request.Method, c.Request.URL.Path, body)
	if err != nil {
		httpx.WriteError(c, fieldError("body", "json", "请求体不是合法的 JSON 对象"))
		return
	}
	ctx := c.Request.Context()
	cfg, err := h.svc.LoadConfig(ctx) // before the transaction: a params cache miss uses the pool (AGENTS.md §8)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var res VoteResult
	resp, err := h.idem.Run(ctx, idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		r, err := h.svc.Vote(ctx, tx, cfg, reviewID, p.UserID, in, h.svc.now())
		if err != nil {
			return 0, nil, err
		}
		res = r
		return http.StatusOK, oapi.Ok{Ok: true}, nil
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if res.Closed {
		// verdict_state is on the claim page. A replay does not know the claim and skips this; the 60 s TTL bounds it.
		h.svc.Pages.Forget(ctx, res.ClaimID)
	}
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
	}
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}

// listAssignedReviews: GET /reviews/assigned?status=open|closed → 200 ReviewTaskPage. open: the tasks waiting for my
// vote, oldest first; closed: the panels I voted on that closed in the last 7 days, newest first. A reviewer sees only
// their own decision: no other reviewer's vote or reason is in the answer (FR-RV-1: votes stay hidden until cast).
func (h *handlers) listAssignedReviews(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	status := c.DefaultQuery("status", "open")
	if status != "open" && status != "closed" {
		httpx.WriteError(c, fieldError("status", "enum", "status 只能是 open 或 closed"))
		return
	}
	page, size, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	out, err := h.svc.Tasks(c.Request.Context(), h.sums, p.UserID, status, page, size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, out)
}

func parsePage(c *gin.Context) (page, size int, err error) {
	page, size = 1, defaultPageSize
	var fields []yterr.FieldError
	if s, ok := c.GetQuery("page"); ok {
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 || n > maxDepth {
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		} else {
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

// taskRow is one row of ListOpenTasks or ListClosedTasks.
type taskRow struct {
	ID, PanelID, ClaimID, PanelStatus string
	DueAt                             *time.Time
	Decision                          *string
	DissentReviewerID                 *string
	DissentUntil                      *time.Time
}

// Tasks builds one page of userID's review tasks on the pool (no transaction is held while the summaries are read).
func (s *Service) Tasks(ctx context.Context, sums Summaries, userID, status string, page, size int) (oapi.ReviewTaskPage, error) {
	q := reviewdb.New(s.Pool)
	off, lim := int32((page-1)*size), int32(size) //nolint:gosec // page*size <= maxDepth
	now := s.now()
	var rows []taskRow
	var total int64
	var err error
	if status == "open" {
		var rs []reviewdb.ListOpenTasksRow
		if rs, err = q.ListOpenTasks(ctx, reviewdb.ListOpenTasksParams{ReviewerID: userID, Off: off, Lim: lim}); err == nil {
			for _, r := range rs {
				rows = append(rows, taskRow(r))
			}
			total, err = q.CountOpenTasks(ctx, userID)
		}
	} else {
		since := now.Add(-closedWindow)
		var rs []reviewdb.ListClosedTasksRow
		if rs, err = q.ListClosedTasks(ctx, reviewdb.ListClosedTasksParams{ReviewerID: userID, Since: since, Off: off, Lim: lim}); err == nil {
			for _, r := range rs {
				rows = append(rows, taskRow(r))
			}
			total, err = q.CountClosedTasks(ctx, reviewdb.CountClosedTasksParams{ReviewerID: userID, Since: since})
		}
	}
	if err != nil {
		return oapi.ReviewTaskPage{}, err
	}
	claimIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		claimIDs = append(claimIDs, r.ClaimID)
	}
	summaries := map[string]oapi.ClaimSummary{}
	if len(claimIDs) > 0 {
		if summaries, err = sums.Summaries(ctx, claimIDs); err != nil {
			return oapi.ReviewTaskPage{}, err
		}
	}
	counts, err := claim.ActiveEvidenceCounts(ctx, s.Pool, claimIDs)
	if err != nil {
		return oapi.ReviewTaskPage{}, err
	}
	items := make([]oapi.ReviewTask, 0, len(rows))
	for _, r := range rows {
		sum, ok := summaries[r.ClaimID]
		if !ok {
			continue // a folded claim has no public summary; its task is not listed
		}
		t := oapi.ReviewTask{
			Id: r.ID, PanelId: r.PanelID, Claim: sum, EvidenceCount: int(counts[r.ClaimID]), DueAt: r.DueAt,
			PanelStatus: oapi.ReviewTaskPanelStatus(r.PanelStatus),
		}
		if r.Decision != nil {
			d := oapi.ReviewTaskMyDecision(*r.Decision)
			t.MyDecision = &d
		}
		if r.DissentReviewerID != nil && *r.DissentReviewerID == userID { // the window is shown to the dissenter only
			t.DissentUntil = r.DissentUntil
			t.CanRequestArbitration = r.DissentUntil != nil && !now.After(*r.DissentUntil)
		}
		items = append(items, t)
	}
	n := int(total)
	return oapi.ReviewTaskPage{
		Items: items, Page: page, PageSize: size, Total: &n, HasMore: int64(page*size) < total,
	}, nil
}

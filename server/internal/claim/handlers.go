package claim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// maxBody bounds createClaim bodies (title 120 characters, source_url 2048).
const maxBody = 16 << 10

// maxCommentBody bounds createComment bodies (500 characters of up to 4 UTF-8 bytes, JSON-escaped).
const maxCommentBody = 8 << 10

type handlers struct {
	svc      *Service
	idem     *idempotency.Service
	accounts auth.AccountStatus // ban state for allowed_actions on guest-callable reads
	limit    *Limiter           // per-user write limits (presignUpload, CI-B-007 (4))
	rdb      *goredis.Client    // lookup cache of bindings and claim-page cache (invalidated after writes); may be nil
	ns       ns.NS
}

func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	// security: [{}, bearerAuth]: guests may search (FR-AC-8); a sent token is checked (401 when bad, CI-044) and
	// counts against the per-user limit like every other guest-callable read (CI-A-014 (1)).
	r.API.GET("/claims", g.Optional(), h.searchClaims)
	r.API.POST("/claims", g.Active(), h.createClaim)
	r.API.GET("/claims/hot", g.Optional(), h.getHotClaims) // static segment: gin matches it before :claim_id
	r.API.GET("/claims/:claim_id", g.Optional(), h.getClaim)
	r.API.GET("/claims/:claim_id/ai-summary", g.Required(), h.getAiSummary) // FR-PL-3: login-only read
	r.API.GET("/claims/:claim_id/comments", g.Optional(), h.listComments)
	r.API.POST("/claims/:claim_id/comments", g.Active(), h.createComment)
	r.API.GET("/claims/:claim_id/evidences", g.Optional(), h.listEvidences)
	r.API.POST("/claims/:claim_id/evidences", g.Active(), h.createEvidence)
	r.API.POST("/uploads/presign", g.Active(), h.presignUpload)
	r.API.POST("/claims/:claim_id/sources", g.Active(), h.bindClaimSource) // contract tag lookup; claim owns claim_sources
	r.API.GET("/favourites", g.Required(), h.listFavourites)               // FR-CL-7; guests 401 LOGIN_REQUIRED
	r.API.POST("/favourites", g.Active(), h.addFavourite)
	r.API.DELETE("/favourites/:favourite_id", g.Active(), h.removeFavourite)
	r.API.GET("/me/claims", g.Required(), h.listMyClaims) // FR-AC-7; a banned author may still list their claims
}

// viewer builds the caller of a guest-callable read. A logged-in caller's ban state is read from PostgreSQL (never
// from the token, conventions §7) before any transaction opens (AGENTS.md §8). A token whose account does not exist
// is 401, as RequireActive answers it.
func (h *handlers) viewer(ctx context.Context) (Viewer, error) {
	p, ok := auth.FromContext(ctx)
	if !ok {
		return Viewer{}, nil
	}
	status, err := h.accounts.Status(ctx, p.UserID)
	if errors.Is(err, auth.ErrUnknownAccount) {
		return Viewer{}, yterr.ErrUnauthenticated.Wrap(err)
	}
	if err != nil {
		return Viewer{}, fmt.Errorf("account status: %w", err)
	}
	return Viewer{LoggedIn: true, UserID: p.UserID, Kind: p.Kind, Banned: status == auth.StatusBanned}, nil
}

// getClaim: GET /claims/{claim_id} → 200 ClaimDetail. Guests allowed (Optional). The contract has no 400 here, so a
// malformed id is 404 like an unknown one.
func (h *handlers) getClaim(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	ctx := c.Request.Context()
	v, err := h.viewer(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	d, err := h.svc.Detail(ctx, v, claimID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

// getAiSummary: GET /claims/{claim_id}/ai-summary → 200 AiSummary for a caller who cast a credibility vote, or the
// creator; 403 VOTE_REQUIRED_FOR_SUMMARY otherwise (E58); 503 AI_UNAVAILABLE while no summary of the current evidence
// exists (E57). A malformed id is 404 like an unknown one (the contract has no 400 here).
func (h *handlers) getAiSummary(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	ctx := c.Request.Context()
	v, err := h.viewer(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	sum, err := h.svc.AiSummary(ctx, v, claimID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, sum)
}

// parsePage validates page and page_size (conventions §5: page ≥ 1, page_size 1–50, default 20). Depth is capped at
// MaxSearchDepth like the other lists, so an OFFSET cannot be made arbitrarily large.
func parsePage(c *gin.Context) (PageQuery, error) {
	q := PageQuery{Page: 1, PageSize: DefaultPageSize}
	var fields []yterr.FieldError
	if s, ok := c.GetQuery("page"); ok {
		n, err := strconv.Atoi(s)
		switch {
		case err != nil && !isDigits(s), err == nil && n < 1:
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		case err != nil || n > MaxSearchDepth:
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "max_depth", Message: depthMsg})
		default:
			q.Page = n
		}
	}
	if s, ok := c.GetQuery("page_size"); ok {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= MaxPageSize {
			q.PageSize = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page_size", Rule: "range_1_50", Message: "每页条数须为 1 到 50"})
		}
	}
	if len(fields) == 0 && q.Page*q.PageSize > MaxSearchDepth {
		fields = append(fields, yterr.FieldError{Field: "page", Rule: "max_depth", Message: depthMsg})
	}
	if len(fields) > 0 {
		return PageQuery{}, yterr.Validation("分页参数不正确", fields...)
	}
	return q, nil
}

// listComments: GET /claims/{claim_id}/comments → 200 CommentPage, newest first. Guests allowed (Optional).
func (h *handlers) listComments(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	q, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	ctx := c.Request.Context()
	v, err := h.viewer(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	res, err := h.svc.Comments(ctx, v, claimID, q)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	total := int(res.Total)
	c.JSON(http.StatusOK, oapi.CommentPage{
		Items: res.Items, Page: q.Page, PageSize: q.PageSize, Total: &total,
		HasMore: hasMore(q.Page, q.PageSize, res.Total),
	})
}

// createComment: POST /claims/{claim_id}/comments (x-idempotent) → 201 Comment. Active: a banned account gets 403
// ACCOUNT_BANNED. The id and the body are checked before the idempotency run; the claim is checked inside it. A
// malformed id is 404 like an unknown one (conventions §1).
func (h *handlers) createComment(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	body, err := idempotency.ReadBody(c, maxCommentBody+1)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	if len(body) > maxCommentBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	text, err := ParseComment(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	// idempotency.Run rather than Handle: the cached claim page (comment_count) is dropped after the commit and before
	// the answer (NFR-CACHE).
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
	// NFR-SEC: ratelimit.comment_per_user_per_minute per user. The number is read before the transaction (a params
	// cache miss takes a pool connection); the limit is applied first inside the idempotency function, so a replay or
	// a duplicate in progress never uses quota or turns into a 429, and a refusal rolls the key back (same reasoning
	// as castVote). The limiter's Redis wait is bounded (limiterRedisTimeout).
	perMinute, err := h.svc.CommentPerMinute(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	resp, err := h.idem.Run(ctx, idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if ok, wait := h.limit.Allow(ctx, "comment", p.UserID, perMinute, time.Minute); !ok {
			return 0, nil, yterr.ErrRateLimited.WithHeader("Retry-After", RetryAfter(wait))
		}
		cm, err := h.svc.CreateComment(ctx, tx, claimID, p.UserID, text, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, cm, nil
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.pages().Forget(ctx, claimID) // also on a replay: heals a first attempt that died between commit and Forget
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
	}
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}

// pages is the claim-page cache this module invalidates after its own writes (comments, evidence, bindings).
func (h *handlers) pages() PageCache { return PageCache{Redis: h.rdb, NS: h.ns, Log: h.svc.Log} }

// maxEvidenceBody bounds createEvidence bodies (1000 characters of up to 4 UTF-8 bytes JSON-escaped, a 2048-character
// link, 5 keys of 512 bytes).
const maxEvidenceBody = 32 << 10

// listEvidences: GET /claims/{claim_id}/evidences → 200 EvidencePage, newest first. Guests allowed (Optional). A
// malformed id is 404 like an unknown one.
func (h *handlers) listEvidences(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	q, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	ctx := c.Request.Context()
	v, err := h.viewer(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	res, err := h.svc.Evidences(ctx, v, claimID, q)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	total := int(res.Total)
	c.JSON(http.StatusOK, oapi.EvidencePage{
		Items: res.Items, Page: q.Page, PageSize: q.PageSize, Total: &total,
		HasMore: hasMore(q.Page, q.PageSize, res.Total),
	})
}

// createEvidence: POST /claims/{claim_id}/evidences (x-idempotent) → 201 Evidence. Active: a banned account gets 403
// ACCOUNT_BANNED. The order follows "Slow work before the transaction" of the idempotency README (CI-B-032 (a)):
//
//  1. the id and the body (E31, E52: nothing is stored, the object store is not asked), the key and the fingerprint;
//  2. idempotency.Lookup on the pool: a replay (the stored 201) and a reused key (422) are answered without calling
//     the object store, so a retry of a committed request never turns into a 400 when the store is down;
//  3. the materials against the object store, outside any transaction: no pool connection is held while the store
//     answers (the MinIO verifier bounds each call with a short timeout, CI-B-006);
//  4. idempotency.Run: the claim row is locked and the evidence written. A refusal of step 3 is answered from inside
//     Run, so a retry that raced its own first request is replayed, as before.
//
// A replay re-signs the download links, so a stored response never hands out an expired one.
func (h *handlers) createEvidence(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	body, err := idempotency.ReadBody(c, maxEvidenceBody+1)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	if len(body) > maxEvidenceBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	in, err := ParseEvidence(body)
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
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	ctx := c.Request.Context()
	req := idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}
	resp, found, err := h.idem.Lookup(ctx, req) // a replay or a reused key never asks the object store
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if !found {
		// The object store is asked here, outside any transaction: no pool connection is held while it answers.
		var mats []Material
		var verr error
		if len(in.Keys) > 0 {
			if mats, verr = h.svc.Materials.Verify(ctx, p.UserID, in.Keys); verr != nil {
				if errors.Is(verr, ErrMaterialsUnavailable) && h.svc.Log != nil {
					// The client sees only a 400; keep the store's cause for the operator (no keys or bodies logged).
					h.svc.Log.WarnContext(ctx, "materials: object store unavailable", "err", verr.Error())
				}
				verr = MaterialError(verr)
			}
		}
		resp, err = h.idem.Run(ctx, req, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			if verr != nil {
				// Run decides the refusal too: a retry whose first request committed after our Lookup is replayed (or
				// gets 409 REQUEST_IN_PROGRESS) instead of a 400; nothing is stored for an error.
				return 0, nil, verr
			}
			ev, err := h.svc.CreateEvidence(ctx, tx, claimID, p.UserID, in, mats, h.svc.Clock.Now())
			if err != nil {
				return 0, nil, err
			}
			return http.StatusCreated, ev, nil
		})
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
	}
	h.pages().Forget(ctx, claimID) // evidence_count; also on a replay (see createComment)
	// C1 after the commit, in its own transaction (ReviewEntry); also on a replay, so a first attempt that died
	// between its commit and this call is healed by the retry. It never fails the answer.
	if h.svc.Reviews != nil {
		h.svc.Reviews.AfterEvidence(ctx, claimID)
	}
	out := resp.Body
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
		if out, err = h.svc.ResignMaterials(ctx, resp.Body); err != nil {
			httpx.WriteError(c, err)
			return
		}
	}
	c.Data(resp.Status, "application/json; charset=utf-8", out)
}

const depthMsg = "最多只能翻到第 10000 条结果，请换个关键词或加筛选"

// verdictFilterMsg is the 400 message of an unknown verdict_filter (CI-C-010 (1)).
const verdictFilterMsg = "状态筛选不正确"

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
	if f, ok := c.GetQuery("verdict_filter"); ok {
		if st, ok := VerdictStates(f); ok {
			q.States = st
		} else {
			bad("verdict_filter", "enum", verdictFilterMsg)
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
	if err := h.svc.counts().Fill(ctx, items); err != nil { // after the search's own read has ended (AGENTS.md §8)
		httpx.WriteError(c, err)
		return
	}
	total := int(res.Total)
	c.JSON(http.StatusOK, oapi.ClaimPage{
		Items: items, Page: q.Page, PageSize: q.PageSize, Total: &total,
		HasMore: hasMore(q.Page, q.PageSize, res.Total),
	})
}

// getHotClaims: GET /claims/hot → 200 ClaimPage (FR-CL-1). Guests allowed (Optional). hot.page_size claims per page,
// hot.top_n in all; a page beyond the list answers empty items (conventions §5), not 400. Redis down → PostgreSQL (E35).
func (h *handlers) getHotClaims(c *gin.Context) {
	page, err := parseHotPage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var states []string // verdict_filter (CI-C-010 (1)); nil = every state
	if f, ok := c.GetQuery("verdict_filter"); ok {
		if states, ok = VerdictStates(f); !ok {
			httpx.WriteError(c, yterr.Validation("热点榜参数不正确",
				yterr.FieldError{Field: "verdict_filter", Rule: "enum", Message: verdictFilterMsg}))
			return
		}
	}
	ctx := c.Request.Context()
	cfg, err := LoadHotListConfig(ctx, h.svc.Params) // before the reads (AGENTS.md §8)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	res, err := h.svc.HotPage(ctx, cfg, page, states)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if err := h.svc.counts().Fill(ctx, res.Items); err != nil {
		httpx.WriteError(c, err)
		return
	}
	total := res.Total
	c.JSON(http.StatusOK, oapi.ClaimPage{Items: res.Items, Page: page, PageSize: cfg.PageSize, Total: &total, HasMore: res.HasMore})
}

// maxHotPage bounds the echoed page number; every page past hot.top_n is empty anyway.
const maxHotPage = 1 << 20

// parseHotPage reads page (default 1). Not a positive integer → 400; a number too large for int is just a page past
// the end (empty items), like any other page past the list.
func parseHotPage(c *gin.Context) (int, error) {
	s, ok := c.GetQuery("page")
	if !ok {
		return 1, nil
	}
	n, err := strconv.Atoi(s)
	switch {
	case err != nil && !isDigits(s), err == nil && n < 1:
		return 0, yterr.Validation("分页参数不正确", yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
	case err != nil || n > maxHotPage:
		return maxHotPage, nil
	}
	return n, nil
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
	// idempotency.Run rather than Handle: the lookup cache entry of source_url must be dropped after the commit and
	// before the 201 is written, so a client that looks the page up right after the 201 finds the claim (FR-PL-1).
	key := c.GetHeader(idempotency.HeaderKey)
	if !idempotency.ValidKey(key) {
		httpx.WriteError(c, idempotency.ErrKeyRequired)
		return
	}
	hash, err := idempotency.RequestHash(c.Request.Method, c.Request.URL.Path, body)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	ctx := c.Request.Context()
	var source *lookup.NormalizedURL
	created := false
	resp, err := h.idem.Run(ctx, idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		in, err := ParseCreate(cfg, body)
		if err != nil {
			return 0, nil, err
		}
		d, err := h.svc.Create(ctx, tx, p.UserID, p.Kind, in, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		source, created = in.Source, true
		return http.StatusCreated, d, nil
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if source != nil { // only a fresh, committed run binds; a replay wrote nothing
		h.forgetSource(ctx, "createClaim", source.URLHash)
	}
	if created { // a new claim may be a candidate of a page whose similar answer is cached (lookup.ForgetSimilar)
		h.forgetSimilar(ctx)
	}
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
	}
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}

// forgetSourceTimeout bounds the cache delete after createClaim or bindClaimSource; it runs on a context the client
// cannot cancel.
const forgetSourceTimeout = 500 * time.Millisecond

// forgetSource invalidates the lookup cache of urlHash once a binding is committed (architecture 9.6 step 5), so the
// side panel finds the claim at once instead of after the cached list expires. It runs even when the client has gone
// away (context.WithoutCancel). A Redis failure is logged (op names the operation) and left to the TTL.
func (h *handlers) forgetSource(ctx context.Context, op, urlHash string) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgetSourceTimeout)
	defer cancel()
	if err := lookup.ForgetURL(fctx, h.rdb, h.ns, urlHash); err != nil && h.svc.Log != nil {
		h.svc.Log.WarnContext(ctx, "lookup cache invalidation failed", "op", op, "err", err.Error())
	}
}

// forgetSimilar makes every cached similar answer of lookupClaims a miss after a new claim is committed, so the next
// lookup of a page like it can show it as a candidate. Same context rules as forgetSource; a failure is logged and the
// cached answers end with their TTL (60 s).
func (h *handlers) forgetSimilar(ctx context.Context) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgetSourceTimeout)
	defer cancel()
	if err := lookup.ForgetSimilar(fctx, h.rdb, h.ns); err != nil && h.svc.Log != nil {
		h.svc.Log.WarnContext(ctx, "lookup similar cache invalidation failed", "op", "createClaim", "err", err.Error())
	}
}

package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
)

const (
	// MaxTitle and MaxSnippet are LookupRequest.title / .snippet maxLength, in characters (spec 13.1).
	MaxTitle   = 200
	MaxSnippet = 500
	// maxBody bounds a lookupClaims body: 2 748 characters at most, each at most 6 bytes as a JSON \u escape.
	maxBody = 32 << 10
)

// domainHashRe is LookupRequest.domain_hash: the first 16 hex characters of SHA-256 of the host (spec 13.1).
var domainHashRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

type handlers struct {
	svc     *Service
	cfg     ConfigSource
	timeout time.Duration
}

func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	// security: [{}, bearerAuth]: guests may look up (FR-AC-8); a token that is sent must be valid (401).
	r.API.POST("/claims/lookup", g.Optional(), h.lookupClaims)
}

// lookupRequest is LookupRequest with every field optional, so a missing field can be told from an empty one.
type lookupRequest struct {
	URL        *string `json:"url"`
	DomainHash *string `json:"domain_hash"`
	Title      *string `json:"title"`
	Snippet    *string `json:"snippet"`
}

// ParseLookup validates a lookupClaims body (LookupRequest, spec 13.1). strip is lookup.strip_params. A URL whose
// normalised form is longer than 2048 characters is dropped and the request goes on with domain_hash, title and
// snippet, as E24 asks the client to do; any other bad field is 400 VALIDATION_FAILED. Messages never echo the
// snippet or the title.
func ParseLookup(body []byte, strip []string) (Input, error) {
	var req lookupRequest
	if len(body) > maxBody {
		return Input{}, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"})
	}
	if err := json.Unmarshal(body, &req); err != nil || !bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{")) {
		return Input{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in Input
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	if req.DomainHash == nil || !domainHashRe.MatchString(*req.DomainHash) {
		bad("domain_hash", "pattern", "域名哈希须为 16 位小写十六进制字符")
	} else {
		in.DomainHash = *req.DomainHash
	}
	if req.URL != nil {
		switch u := *req.URL; {
		case utf8.RuneCountInString(u) > MaxURLLength:
			bad("url", "max_length", "网址不能超过 "+strconv.Itoa(MaxURLLength)+" 个字符")
		default:
			n, err := NormalizeURL(u, strip)
			switch {
			case errors.Is(err, ErrTooLong): // the normalised form grew past the limit: like an unsent URL (E24)
			case err != nil:
				bad("url", "url", "网址不正确，只支持 http 和 https 网页")
			default:
				in.URL = &n
			}
		}
	}
	text := func(field string, p *string, limit int, msg string) string {
		if p == nil {
			return ""
		}
		switch {
		case !utf8.ValidString(*p):
			bad(field, "charset", "内容不是合法的 UTF-8 文本")
		case utf8.RuneCountInString(*p) > limit:
			bad(field, "max_length", msg)
		default:
			return *p
		}
		return ""
	}
	in.Title = text("title", req.Title, MaxTitle, "页面标题不能超过 200 个字")
	in.Snippet = text("snippet", req.Snippet, MaxSnippet, "正文片段不能超过 500 个字")
	if len(fields) > 0 {
		return Input{}, yterr.Validation("查询参数不正确", fields...)
	}
	return in, nil
}

// lookupClaims: POST /claims/lookup → 200 LookupResponse. Guests allowed; the answer does not depend on the caller.
// Nothing is written: the snippet is used for this query only (spec 13.1).
func (h *handlers) lookupClaims(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBody+1))
	if err != nil || len(body) == 0 {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), h.timeout)
	defer cancel()
	cfg, err := h.cfg.Load(ctx)
	if err != nil {
		h.fail(ctx, c, fmt.Errorf("lookup config: %w", err))
		return
	}
	in, err := ParseLookup(body, cfg.StripParams)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	res, err := h.svc.Lookup(ctx, cfg, in)
	if err != nil {
		h.fail(ctx, c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// fail answers 503 for every failure after validation (E13: the side panel shows 暂时无法查询, the page keeps working)
// and logs the cause; causes are database or config errors, never request text.
func (h *handlers) fail(ctx context.Context, c *gin.Context, err error) {
	if h.svc.Log != nil {
		h.svc.Log.ErrorContext(ctx, "lookupClaims failed", "err", err.Error())
	}
	var e *yterr.Error
	if errors.As(err, &e) {
		httpx.WriteError(c, e)
		return
	}
	httpx.WriteError(c, unavailable(err))
}

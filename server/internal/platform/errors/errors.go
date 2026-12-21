// Package errors defines the application error that every handler returns and httpx renders as the standard body
// `{code, message, request_id, details}` (docs/conventions.md §4). Codes are the ErrorCode enum of api/openapi.yaml.
// Import it as `yterr` to avoid confusion with the standard library.
package errors

import (
	"fmt"
	"net/http"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Error is an error with an HTTP status, a stable code and a Chinese user-facing message.
type Error struct {
	Status  int
	Code    oapi.ErrorCode
	Message string
	Details any
	Headers map[string]string // extra response headers, e.g. Retry-After on 429
	cause   error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.Code, e.cause)
	}
	return string(e.Code)
}

// Unwrap returns the wrapped cause (never sent to the client).
func (e *Error) Unwrap() error { return e.cause }

// New creates an error.
func New(status int, code oapi.ErrorCode, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// WithDetails returns a copy with details set.
func (e *Error) WithDetails(d any) *Error { c := *e; c.Details = d; return &c }

// WithHeader returns a copy that also sets response header k to v.
func (e *Error) WithHeader(k, v string) *Error {
	c := *e
	c.Headers = make(map[string]string, len(e.Headers)+1)
	for hk, hv := range e.Headers {
		c.Headers[hk] = hv
	}
	c.Headers[k] = v
	return &c
}

// Wrap returns a copy that remembers cause for the logs.
func (e *Error) Wrap(cause error) *Error { c := *e; c.cause = cause; return &c }

// Platform-level errors used by the skeleton. The Chinese wording of these four is not given by the spec
// (see docs/contract-issues.md CI-030); module errors use the wording of PRD chapter 11/13.
var (
	ErrNotFound    = New(http.StatusNotFound, oapi.NOTFOUND, "内容不存在或已被删除")
	ErrInternal    = New(http.StatusInternalServerError, oapi.INTERNAL, "服务器开小差了，请稍后重试")
	ErrUnavailable = New(http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE, "服务暂时不可用，请稍后重试")
	ErrRateLimited = New(http.StatusTooManyRequests, oapi.RATELIMITED, "请求过于频繁，请稍后再试")
)

// Shared errors of the M1 modules. Wording: LOGIN_REQUIRED is the spec's E14 prompt; the others are drafts listed in
// docs/contract-issues.md CI-038 (the spec gives no text for them).
var (
	ErrLoginRequired   = New(http.StatusUnauthorized, oapi.LOGINREQUIRED, "完整功能请登录")
	ErrUnauthenticated = New(http.StatusUnauthorized, oapi.UNAUTHENTICATED, "登录已过期，请重新登录")
	ErrForbidden       = New(http.StatusForbidden, oapi.FORBIDDEN, "没有权限执行该操作")
	ErrAccountBanned   = New(http.StatusForbidden, oapi.ACCOUNTBANNED, "账号已被封禁") // E41 wording (PRD 13)
	ErrIllegalState    = New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "当前状态不允许该操作，请刷新后重试")
)

// FieldError is one entry of details.fields of VALIDATION_FAILED (docs/conventions.md §4).
type FieldError struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Validation returns 400 VALIDATION_FAILED with the user-facing message and details.fields.
func Validation(message string, fields ...FieldError) *Error {
	if fields == nil {
		fields = []FieldError{}
	}
	return New(http.StatusBadRequest, oapi.VALIDATIONFAILED, message).WithDetails(map[string]any{"fields": fields})
}

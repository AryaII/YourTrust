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

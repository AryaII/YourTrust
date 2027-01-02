// Package httpx builds the Gin engine shared by every module: request id, JSON access log, panic recovery, the
// standard error body, health endpoints and the route groups modules register on.
package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// HeaderRequestID is the request id header (docs/conventions.md §1). Nginx sets it; Go creates one if absent.
const HeaderRequestID = "X-Request-Id"

var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// Routes are the groups a module registers its handlers on.
type Routes struct {
	API   *gin.RouterGroup // /api/v1
	Admin *gin.RouterGroup // /admin/api/v1
	// Root is the engine itself, for the few routes outside the public API: the dev-only mock payment page
	// (/mock-gateway/...). Nginx must route each such prefix explicitly (infra/nginx/nginx.conf).
	Root *gin.RouterGroup
}

// Module is what every internal/<module> package hands to cmd/api: a name and a route registration function.
type Module struct {
	Name     string
	Register func(*Routes)
}

// NewEngine returns a Gin engine with the shared middleware and the 404/405 bodies.
func NewEngine(log *slog.Logger) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.HandleMethodNotAllowed = false
	e.Use(RequestID(), AccessLog(log), Recovery(log))
	e.NoRoute(func(c *gin.Context) { WriteError(c, yterr.ErrNotFound) })
	return e
}

// Mount creates the route groups and lets every module register.
func Mount(e *gin.Engine, mods []Module) *Routes {
	r := &Routes{API: e.Group("/api/v1"), Admin: e.Group("/admin/api/v1"), Root: &e.RouterGroup}
	for _, m := range mods {
		m.Register(r)
	}
	return r
}

// RequestID takes X-Request-Id from the request (if well-formed) or creates one, and stores it in the context and
// the response header.
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(HeaderRequestID)
		if !requestIDRe.MatchString(id) {
			id = ids.NewULID()
		}
		c.Request = c.Request.WithContext(logging.WithRequestID(c.Request.Context(), id))
		c.Header(HeaderRequestID, id)
		c.Next()
	}
}

// AccessLog writes one JSON line per request with the route template (never the raw path or query), and the
// statements the request sent to PostgreSQL and the time it waited for them (db_queries, db_ms; CI-O-007): it puts a
// db.Stats into the request context, which db.Tracer fills for every statement run with that context or one derived
// from it. latency_ms and db_ms are in milliseconds with microsecond precision (three decimals; latency_ms was whole
// milliseconds before CI-D-017 (6)). The same route template, method, status and duration feed http_requests_total and
// http_request_duration_seconds (platform/metrics, CI-O-010).
//
// Level (docs/conventions.md §4, CI-B-036 (4)): INFO below 500, ERROR from 500, except a 503 SERVICE_UNAVAILABLE that
// WriteError classed as expected (unavailable=busy or unavailable=timeout, see unavailableReason): WARN. Every 503
// SERVICE_UNAVAILABLE written by WriteError carries the key unavailable; one of a dependency that is really down says
// unavailable=dependency and stays ERROR. The status and the metrics do not depend on the level.
func AccessLog(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		ctx, stats := db.WithStats(c.Request.Context())
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		code, _ := c.Get(ctxErrorCode)
		status := c.Writer.Status()
		lvl := slog.LevelInfo
		reason := ""
		if status >= 500 {
			lvl = slog.LevelError
			if r, ok := c.Get(ctxUnavailable); ok && status == http.StatusServiceUnavailable {
				reason, _ = r.(string)
				if reason == unavailableBusy || reason == unavailableTimeout {
					lvl = slog.LevelWarn
				}
			}
		}
		elapsed := time.Since(start)
		metrics.ObserveRequest(route, c.Request.Method, status, elapsed)
		attrs := []any{"route", route, "method", c.Request.Method, "status", status,
			"latency_ms", millis(elapsed), "error_code", code,
			"db_queries", stats.Queries(), "db_ms", millis(stats.Duration())}
		if reason != "" {
			attrs = append(attrs, "unavailable", reason)
		}
		log.Log(c.Request.Context(), lvl, "http request", attrs...)
	}
}

// millis is d in milliseconds with microsecond precision (three decimals, the rest truncated): latency_ms and db_ms
// of the request line (docs/conventions.md §8, CI-D-017 (6)), so that their ratio means something on a fast route.
func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// Recovery turns a panic into 500 INTERNAL with the request id; the panic value is logged, never returned.
func Recovery(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if p := recover(); p != nil {
				log.ErrorContext(c.Request.Context(), "panic", "panic", p)
				WriteError(c, yterr.ErrInternal)
				c.Abort()
			}
		}()
		c.Next()
	}
}

const (
	ctxErrorCode   = "yt.error_code"
	ctxUnavailable = "yt.unavailable" // why a 503 SERVICE_UNAVAILABLE was answered, see unavailableReason
)

// The values of the access log key unavailable (CI-B-036 (4)).
const (
	unavailableBusy       = "busy"       // refused on purpose: a full gate or fallback (the error sets Retry-After)
	unavailableTimeout    = "timeout"    // a deadline ended the wait for a connection or a statement, or the caller left
	unavailableDependency = "dependency" // anything else: a dependency refused or failed; logged at ERROR
)

// WriteError renders err as the standard error body. Errors that are not *yterr.Error become 500 INTERNAL, except
// those that only say a dependency did not answer in time (timedOut): they become 503 SERVICE_UNAVAILABLE.
func WriteError(c *gin.Context, err error) {
	var e *yterr.Error
	if !errors.As(err, &e) {
		e = yterr.ErrInternal.Wrap(err)
	}
	if e.Code == oapi.INTERNAL && timedOut(c.Request.Context(), err) {
		e = yterr.ErrUnavailable.Wrap(err)
	}
	c.Set(ctxErrorCode, string(e.Code))
	if e.Status == http.StatusServiceUnavailable && e.Code == oapi.SERVICEUNAVAILABLE {
		c.Set(ctxUnavailable, unavailableReason(c.Request.Context(), e, err))
	}
	for k, v := range e.Headers {
		c.Header(k, v)
	}
	body := oapi.Error{Code: e.Code, Message: e.Message, RequestId: logging.RequestID(c.Request.Context())}
	if e.Details != nil {
		d := e.Details
		body.Details = &d
	}
	c.AbortWithStatusJSON(e.Status, body)
}

// timedOut says that err is an overload, not a bug (CI-O-016): a deadline ended the wait for a pool connection or a
// statement (pgxpool returns the bare context error when Acquire gives up; pgconn wraps it when a running statement is
// cut off), or the request's own context was cancelled because the client or Nginx (proxy_read_timeout) went away
// while it waited. A context.Canceled while the client is still there stays 500: something of ours cancelled it.
// Only errors that would otherwise be 500 INTERNAL are mapped; a module's own error keeps its status.
func timedOut(req context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || (errors.Is(err, context.Canceled) && req.Err() != nil)
}

// unavailableReason says why e, a 503 SERVICE_UNAVAILABLE built from err, was answered, for the level of the access
// log (docs/conventions.md §4, CI-B-036 (4)). busy: the error sets Retry-After, which a module adds only when it
// refuses work on purpose because a bound is reached and asks the client to come back (lookup's ErrLookupBusy and
// claim's ErrSearchBusy, CI-B-035 (1)); a dependency that is down gives no such promise. timeout: the cause is a
// deadline, or the caller's own context ended while it waited (timedOut): the wait for a pool connection or a
// statement was cut, which is what load does. dependency: everything else (a refused connection, an unconfigured
// store, a failed readiness check). Other codes on 503 (AI_UNAVAILABLE) are not classed and stay ERROR.
func unavailableReason(req context.Context, e *yterr.Error, err error) string {
	switch {
	case timedOut(req, err):
		return unavailableTimeout
	case e.Headers["Retry-After"] != "":
		return unavailableBusy
	default:
		return unavailableDependency
	}
}

// Check is one readiness probe.
type Check func(ctx context.Context) error

// Health registers GET /healthz (process alive) and GET /readyz (every check passes within timeout).
// The checks run in parallel on one shared deadline, so the answer takes at most one timeout (CI-A-034; the compose
// healthcheck allows 3 s, YT_READY_TIMEOUT defaults to 2 s). A check that has not succeeded when the deadline passes
// counts as failed, also one that ignores its context; it finishes in the background.
func Health(e *gin.Engine, log *slog.Logger, timeout time.Duration, checks map[string]Check) {
	e.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, oapi.Ok{Ok: true}) })
	e.GET("/readyz", func(c *gin.Context) {
		rctx := c.Request.Context()
		ctx, cancel := context.WithTimeout(rctx, timeout)
		defer cancel()
		type result struct {
			name string
			err  error
		}
		results := make(chan result, len(checks)) // buffered: a late check never blocks on send
		for name, chk := range checks {
			go func(name string, chk Check) { results <- result{name, chk(ctx)} }(name, chk)
		}
		failed := map[string]string{}
		pending := make(map[string]bool, len(checks))
		for name := range checks {
			pending[name] = true
		}
	wait:
		for len(pending) > 0 {
			select {
			case r := <-results:
				delete(pending, r.name)
				if r.err != nil {
					failed[r.name] = "unreachable"
					if rctx.Err() == nil { // the caller is still there: a real failure
						log.WarnContext(rctx, "readiness check failed", "check", r.name, "err", r.err.Error())
					}
				}
			case <-ctx.Done():
				for name := range pending {
					failed[name] = "unreachable"
					if rctx.Err() == nil {
						log.WarnContext(rctx, "readiness check failed", "check", name, "err", ctx.Err().Error())
					}
				}
				break wait
			}
		}
		if rctx.Err() != nil { // the caller (e.g. the healthcheck at its 3 s) left: not a dependency failure
			log.DebugContext(rctx, "readiness caller gone", "pending", len(pending), "failed", len(failed))
		}
		if len(failed) > 0 {
			e := yterr.ErrUnavailable.WithDetails(map[string]any{"failed": failed})
			if rctx.Err() != nil { // the caller left first: the access log says timeout (WARN), not dependency
				e = e.Wrap(rctx.Err())
			}
			WriteError(c, e)
			return
		}
		c.JSON(http.StatusOK, oapi.Ok{Ok: true})
	})
}

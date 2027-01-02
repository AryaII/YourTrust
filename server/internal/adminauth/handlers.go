package adminauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ── Where the admin tokens travel (AdminClientKind, docs/conventions.md §7) ──
//
// Cookie mode (the admin console): X-YT-Client: web. The refresh token is in yt_admin_rt and the device token in
// yt_admin_device, both HttpOnly, Secure, SameSite=Strict, Path=/admin/api/v1/auth, and the body carries "" for both.
// Body mode (scripts, tests): no header; both travel in the body. Never mixed. A token that came by cookie is never
// written into a body or a log.
const (
	RefreshCookie = "yt_admin_rt"
	DeviceCookie  = "yt_admin_device"
	CookiePath    = "/admin/api/v1/auth"
	ClientHeader  = "X-YT-Client"
)

const maxBody = 4 << 10

type handlers struct {
	svc     *Service
	ipLimit auth.RateLimiter // nil: no per-address limit (module tests)
}

// ipPerMinuteKey is the per-address limit of the sign-in steps, the parameter of login and register.
const ipPerMinuteKey = "auth.ip_per_minute"

func (h *handlers) routes(r *httpx.Routes, g auth.Gates, logoutGate gin.HandlerFunc) {
	r.Admin.POST("/auth/login", h.perAddress("admin_login_ip"), h.login)        // security: []
	r.Admin.POST("/auth/verify-2fa", h.perAddress("admin_verify_ip"), h.verify) // security: []
	// security: []: the refresh token is the credential, random and used once; under the guest limit only, as
	// refreshToken (CI-O-013)
	r.Admin.POST("/auth/refresh", h.refresh)
	r.Admin.POST("/auth/logout", logoutGate, h.logout) // AdminOp without the per-user limit
	r.Admin.GET("/me", g.AdminOp("adminMe"), h.me)
}

// perAddress admits at most auth.ip_per_minute requests of action per client address in any minute (IPv4, or the
// IPv6 /64), else 429 RATE_LIMITED with Retry-After, before any password hash or code check.
func (h *handlers) perAddress(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.ipLimit == nil {
			return
		}
		ctx := c.Request.Context()
		n, err := h.svc.params.Int(ctx, ipPerMinuteKey)
		if err == nil && n < 1 {
			err = fmt.Errorf("config_params %q must be positive, got %d", ipPerMinuteKey, n)
		}
		if err != nil {
			httpx.WriteError(c, err)
			c.Abort()
			return
		}
		if ok, wait := h.ipLimit.Allow(ctx, action, addrSubject(c.ClientIP()), n, time.Minute); !ok {
			secs := max(int64((wait+time.Second-1)/time.Second), 1)
			httpx.WriteError(c, yterr.ErrRateLimited.WithHeader("Retry-After", strconv.FormatInt(secs, 10)))
			c.Abort()
		}
	}
}

// webClient reads X-YT-Client: web → cookie mode; absent → body mode; anything else → 400 (the enum has web only).
func webClient(c *gin.Context) (web, ok bool) {
	switch c.GetHeader(ClientHeader) {
	case "web":
		return true, true
	case "":
		return false, true
	default:
		httpx.WriteError(c, yterr.Validation("客户端类型不正确",
			yterr.FieldError{Field: ClientHeader, Rule: "enum", Message: "只能是 web"}))
		return false, false
	}
}

func badJSON() *yterr.Error {
	return yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
}

// decode reads a JSON object into v; optional allows an empty body (adminLogout).
func decode(c *gin.Context, v any, optional bool) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err != nil {
		httpx.WriteError(c, badJSON())
		return false
	}
	if optional && len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, v) != nil {
		httpx.WriteError(c, badJSON())
		return false
	}
	return true
}

func cookieValue(c *gin.Context, name string) string {
	ck, err := c.Request.Cookie(name)
	if err != nil {
		return ""
	}
	return ck.Value
}

// setCookie writes name with exactly the attributes of §7; maxAge < 0 clears it.
func setCookie(c *gin.Context, name, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{Name: name, Value: value, Path: CookiePath, MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func clearRefreshCookie(c *gin.Context) { setCookie(c, RefreshCookie, "", -1) }

// refused: a 401 or 403 makes the refresh cookie useless, so it is cleared; a 5xx keeps it, and so does a token that
// is already spent (the loser of two refreshes must not delete the winner's new cookie).
func refused(err error) bool {
	if errors.Is(err, errRefreshSpent) {
		return false
	}
	var e *yterr.Error
	return errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

// login: POST /admin/api/v1/auth/login → 200 AdminLoginStep1.
func (h *handlers) login(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b oapi.AdminLoginRequest
	if !decode(c, &b, false) {
		return
	}
	device := ""
	if web {
		device = cookieValue(c, DeviceCookie)
	} else if b.DeviceToken != nil {
		device = *b.DeviceToken
	}
	out, err := h.svc.Login(c.Request.Context(), b.Account, b.Password, device, c.ClientIP())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// verify: POST /admin/api/v1/auth/verify-2fa → 200 AdminTokenPair.
func (h *handlers) verify(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b oapi.AdminVerify2fa
	if !decode(c, &b, false) {
		return
	}
	in, err := h.svc.Verify(c.Request.Context(), b.ChallengeId, b.Code, b.TrustDevice != nil && *b.TrustDevice, c.ClientIP())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.deliver(c, in, web)
}

// deliver answers 200 with the pair; in cookie mode the tokens go into their cookies and the body carries "".
func (h *handlers) deliver(c *gin.Context, in SignIn, web bool) {
	p := in.Pair
	p.DeviceToken = in.DeviceToken
	if web {
		secs := int(in.RefreshExp.Sub(h.svc.clock.Now()) / time.Second)
		if secs <= 0 {
			httpx.WriteError(c, fmt.Errorf("admin refresh cookie: token already expired"))
			return
		}
		setCookie(c, RefreshCookie, p.RefreshToken, secs)
		if in.DeviceToken != "" {
			setCookie(c, DeviceCookie, in.DeviceToken, int(in.DeviceTTL/time.Second))
		}
		p.RefreshToken, p.DeviceToken = "", ""
	}
	c.JSON(http.StatusOK, p)
}

// refresh: POST /admin/api/v1/auth/refresh → 200 AdminTokenPair. A non-empty refresh_token is body mode; an empty
// one needs X-YT-Client: web and reads yt_admin_rt (401 without the header or the cookie).
func (h *handlers) refresh(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b oapi.AdminRefreshRequest
	if !decode(c, &b, false) {
		return
	}
	if b.RefreshToken != "" {
		in, err := h.svc.Refresh(c.Request.Context(), b.RefreshToken)
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		h.deliver(c, in, false)
		return
	}
	if !web {
		httpx.WriteError(c, yterr.ErrUnauthenticated)
		return
	}
	tok := cookieValue(c, RefreshCookie)
	if tok == "" {
		clearRefreshCookie(c)
		httpx.WriteError(c, yterr.ErrUnauthenticated)
		return
	}
	in, err := h.svc.Refresh(c.Request.Context(), tok)
	if err != nil {
		if refused(err) {
			clearRefreshCookie(c)
		}
		httpx.WriteError(c, err)
		return
	}
	h.deliver(c, in, true)
}

// logout: POST /admin/api/v1/auth/logout → 200 Ok. Revokes the access token of the request and the refresh token it
// can find (the body's when non-empty, else yt_admin_rt with the header); with the header and no body token it clears
// yt_admin_rt. yt_admin_device is never touched.
func (h *handlers) logout(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b oapi.AdminRefreshRequest
	if !decode(c, &b, true) {
		return
	}
	tok := b.RefreshToken
	fromCookie := tok == "" && web
	if fromCookie {
		tok = cookieValue(c, RefreshCookie)
	}
	p, _ := auth.FromContext(c.Request.Context())
	access := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") // AdminOp has checked the shape
	if err := h.svc.Logout(c.Request.Context(), p.UserID, access, tok); err != nil {
		if fromCookie && refused(err) {
			clearRefreshCookie(c)
		}
		httpx.WriteError(c, err)
		return
	}
	if fromCookie {
		clearRefreshCookie(c)
	}
	c.JSON(http.StatusOK, oapi.Ok{Ok: true})
}

// me: GET /admin/api/v1/me → 200 AdminMe.
func (h *handlers) me(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	me, err := h.svc.Me(c.Request.Context(), p.UserID, auth.RolesFromContext(c.Request.Context()))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, me)
}

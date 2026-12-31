package account

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// maxBody bounds request bodies of this module.
const maxBody = 8 << 10

// maxSettingsBody bounds updateSettings: 200 skip_domains of up to 255 characters, each \uXXXX-escaped at worst.
const maxSettingsBody = 512 << 10

type handlers struct {
	svc     *Service
	ipLimit RateLimiter // nil: no per-address limit (module tests)
	params  IntParams   // auth.ip_per_minute; read only when ipLimit is set
	idem    *idempotency.Service
}

func (h *handlers) routes(r *httpx.Routes, v, logoutV auth.Verifier, g auth.Gates) {
	r.API.GET("/settings", g.Required(), h.getSettings)
	r.API.PUT("/settings", g.Active(), h.updateSettings)
	r.API.GET("/settings/eligibility", g.Required(), h.getRoleEligibility)                // FR-AC-6, CI-O-005
	r.API.POST("/settings/reviewer", g.Active(), h.switchRole(false))                     // FR-AC-6
	r.API.POST("/settings/arbitrator", g.Active(), h.switchRole(true))                    // FR-AC-6
	r.API.POST("/auth/register", ipLimit(h.ipLimit, h.params, "register_ip"), h.register) // security: []; auth.ip_per_minute per address
	r.API.POST("/auth/login", ipLimit(h.ipLimit, h.params, "login_ip"), h.login)          // security: []; counted apart from register
	r.API.POST("/auth/refresh", h.refresh)                                                // security: [] — the refresh token is the credential
	r.API.POST("/auth/logout", auth.Required(logoutV), h.logout)                          // no per-user limit (CI-O-012 (1)); no ban check (§7)
	r.API.GET("/me", auth.Required(v), h.getMe)
	r.API.GET("/users/:user_id", g.Optional(), h.getUserProfile)       // FR-AC-7; security [{}, bearerAuth]
	r.API.GET("/certifications", g.Required(), h.listMyCertifications) // FR-AC-2, CI-C-016 (6)
	r.API.POST("/certifications", g.Active(), h.createCertification)   // FR-AC-2, CI-B-030
}

func badJSON() *yterr.Error {
	return yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
}

// decode reads a JSON object into v. Wrong types or a non-object body are 400 VALIDATION_FAILED.
func decode(c *gin.Context, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err := dec.Decode(v); err != nil {
		httpx.WriteError(c, badJSON())
		return false
	}
	return true
}

type registerBody struct {
	Nickname string  `json:"nickname"`
	Email    *string `json:"email"`
	Phone    *string `json:"phone"`
	Password string  `json:"password"`
	Channel  string  `json:"channel"`
}

// register: POST /auth/register → 201 TokenPair. E37/E38 → 409, E39 → 400. X-YT-Client: web → cookie mode
// (deliver).
func (h *handlers) register(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b registerBody
	if !decode(c, &b) {
		return
	}
	tp, err := h.svc.Register(c.Request.Context(), RegisterInput{
		Nickname: b.Nickname, Email: b.Email, Phone: b.Phone, Password: b.Password, Channel: b.Channel,
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.deliver(c, http.StatusCreated, tp, web)
}

// login: POST /auth/login → 200 TokenPair. E40 → 429 LOGIN_LOCKED, E41 → 403 ACCOUNT_BANNED. X-YT-Client: web →
// cookie mode (deliver).
func (h *handlers) login(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	var b oapi.LoginRequest
	if !decode(c, &b) {
		return
	}
	tp, err := h.svc.Login(c.Request.Context(), b.Account, b.Password, clientSubject(c.ClientIP()))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.deliver(c, http.StatusOK, tp, web)
}

// deliver answers status with tp. In cookie mode the refresh token goes into the cookie for its issued life and the
// body holds refresh_token "" (CI-O-012 (2)); in body mode tp is written as it is.
func (h *handlers) deliver(c *gin.Context, status int, tp oapi.TokenPair, cookie bool) {
	if cookie {
		info, err := h.svc.Tokens.ParseRefresh(tp.RefreshToken)
		if err == nil {
			err = setRefreshCookie(c, tp.RefreshToken, info.Lifetime)
		}
		if err != nil {
			httpx.WriteError(c, fmt.Errorf("refresh cookie: %w", err))
			return
		}
		tp.RefreshToken = ""
	}
	c.JSON(status, tp)
}

// refresh: POST /auth/refresh → 200 TokenPair (rotation). A non-empty refresh_token in the body is body mode: the
// new pair comes back in the body and the cookie is neither read nor touched. Otherwise cookie mode: X-YT-Client: web
// is required and the cookie must hold a token (401 UNAUTHENTICATED otherwise); success rotates the cookie, a refusal
// (401, 403) clears it, a 503 keeps it.
func (h *handlers) refresh(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	tok, ok := optionalRefresh(c)
	if !ok {
		return
	}
	if tok != "" {
		tp, err := h.svc.Refresh(c.Request.Context(), tok)
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		c.JSON(http.StatusOK, tp)
		return
	}
	if !web {
		httpx.WriteError(c, yterr.ErrUnauthenticated) // cookie mode needs the header; the cookie is not touched
		return
	}
	if tok = cookieToken(c); tok == "" {
		clearRefreshCookie(c)
		httpx.WriteError(c, yterr.ErrUnauthenticated)
		return
	}
	tp, err := h.svc.Refresh(c.Request.Context(), tok)
	if err != nil {
		if refused(err) {
			clearRefreshCookie(c)
		}
		httpx.WriteError(c, err)
		return
	}
	h.deliver(c, http.StatusOK, tp, true)
}

// logout: POST /auth/logout → 200 Ok. Revokes the caller's access token and the refresh token of the request (an
// invalid or foreign refresh token is ignored): the one in the body when it is non-empty (the cookie is then neither
// read nor touched), else the one in the cookie, which needs X-YT-Client: web and a cookie (401 UNAUTHENTICATED
// otherwise, nothing revoked). In cookie mode the cookie is cleared on 200 and on a refusal; a 503 keeps it for a retry.
func (h *handlers) logout(c *gin.Context) {
	web, ok := webClient(c)
	if !ok {
		return
	}
	tok, ok := optionalRefresh(c)
	if !ok {
		return
	}
	fromCookie := tok == ""
	if fromCookie {
		if !web {
			httpx.WriteError(c, yterr.ErrUnauthenticated)
			return
		}
		if tok = cookieToken(c); tok == "" {
			clearRefreshCookie(c)
			httpx.WriteError(c, yterr.ErrUnauthenticated)
			return
		}
	}
	p, _ := auth.FromContext(c.Request.Context())
	access := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") // auth.Required has checked the shape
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

// getSettings: GET /settings → 200 Settings (table defaults when the user never saved any).
func (h *handlers) getSettings(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	s, err := h.svc.Settings(c.Request.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

// getRoleEligibility: GET /settings/eligibility → 200 RoleEligibility (CI-O-005, roles.go Eligibility).
func (h *handlers) getRoleEligibility(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	e, err := h.svc.Eligibility(c.Request.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, e)
}

// updateSettings: PUT /settings → 200 Settings. Partial update; skip_domains is replaced as a whole, normalised and
// de-duplicated (CI-C-007 (3)). An invalid body changes nothing (400 VALIDATION_FAILED with details.fields).
func (h *handlers) updateSettings(c *gin.Context) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxSettingsBody))
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	patch, verr := parseSettingsUpdate(raw)
	if verr != nil {
		httpx.WriteError(c, verr)
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	s, err := h.svc.UpdateSettings(c.Request.Context(), p.UserID, patch)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

// switchRole: POST /settings/reviewer and POST /settings/arbitrator → 200 Settings. Turning on without the
// eligibility → 403 FORBIDDEN with details.gaps; an AI account → 403 FORBIDDEN (roles.go).
func (h *handlers) switchRole(arbitrator bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
		if err != nil {
			httpx.WriteError(c, badJSON())
			return
		}
		enabled, err := ParseRoleSwitch(raw)
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		p, _ := auth.FromContext(c.Request.Context())
		var s oapi.Settings
		if arbitrator {
			s, err = h.svc.SwitchArbitrator(c.Request.Context(), p.UserID, enabled)
		} else {
			s, err = h.svc.SwitchReviewer(c.Request.Context(), p.UserID, enabled)
		}
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
		c.JSON(http.StatusOK, s)
	}
}

// getMe: GET /me → 200 UserMe.
func (h *handlers) getMe(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	me, err := h.svc.Me(c.Request.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, me)
}

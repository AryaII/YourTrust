package account

import (
	"bytes"
	"encoding/json"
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

// register: POST /auth/register → 201 TokenPair. E37/E38 → 409, E39 → 400.
func (h *handlers) register(c *gin.Context) {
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
	c.JSON(http.StatusCreated, tp)
}

// login: POST /auth/login → 200 TokenPair. E40 → 429 LOGIN_LOCKED, E41 → 403 ACCOUNT_BANNED.
func (h *handlers) login(c *gin.Context) {
	var b oapi.LoginRequest
	if !decode(c, &b) {
		return
	}
	tp, err := h.svc.Login(c.Request.Context(), b.Account, b.Password, clientSubject(c.ClientIP()))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, tp)
}

func refreshField(c *gin.Context) (string, bool) {
	var b oapi.RefreshRequest
	if !decode(c, &b) {
		return "", false
	}
	if b.RefreshToken == "" {
		httpx.WriteError(c, yterr.Validation("缺少刷新令牌",
			yterr.FieldError{Field: "refresh_token", Rule: "required", Message: "缺少刷新令牌"}))
		return "", false
	}
	return b.RefreshToken, true
}

// refresh: POST /auth/refresh → 200 TokenPair (rotation).
func (h *handlers) refresh(c *gin.Context) {
	tok, ok := refreshField(c)
	if !ok {
		return
	}
	tp, err := h.svc.Refresh(c.Request.Context(), tok)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, tp)
}

// logoutRefresh reads the optional logout body (CI-043): no body, or a body without refresh_token, gives "" (only
// the access token is revoked). A body that is not a JSON object is still 400 VALIDATION_FAILED.
func logoutRefresh(c *gin.Context) (string, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err != nil {
		httpx.WriteError(c, badJSON())
		return "", false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", true
	}
	var b oapi.RefreshRequest
	if err := json.Unmarshal(raw, &b); err != nil {
		httpx.WriteError(c, badJSON())
		return "", false
	}
	return b.RefreshToken, true
}

// logout: POST /auth/logout → 200 Ok. Revokes the caller's access token and, when the body has one, the refresh
// token (an invalid or foreign refresh token is ignored).
func (h *handlers) logout(c *gin.Context) {
	tok, ok := logoutRefresh(c)
	if !ok {
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	access := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") // auth.Required has checked the shape
	if err := h.svc.Logout(c.Request.Context(), p.UserID, access, tok); err != nil {
		httpx.WriteError(c, err)
		return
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

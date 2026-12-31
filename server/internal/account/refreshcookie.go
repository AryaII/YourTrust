package account

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ── Where the refresh token travels (CI-O-012 (2), docs/conventions.md §7) ──
//
// Two modes, chosen by the request and never mixed. Cookie mode (the website): login and register with the header
// X-YT-Client: web put the refresh token into the cookie yt_rt and answer refresh_token "". refreshToken and logout
// with an empty refresh_token (or no body) read the cookie and need the same header, else 401 UNAUTHENTICATED; a
// successful refresh rotates the cookie, logout and a refused refresh clear it. Body mode (the extension): no header
// or plugin, the token is in the body as before; a non-empty refresh_token in a request is the only one used, and the
// cookie is neither read nor touched. A token that came by cookie is never written into a response body or a log.

const (
	// RefreshCookie is the name of the HttpOnly refresh-token cookie.
	RefreshCookie = "yt_rt"
	// RefreshCookiePath limits the cookie to the auth routes: no other request carries it.
	RefreshCookiePath = "/api/v1/auth"
	// ClientHeader names the client: web = cookie mode, absent or plugin = body mode (parameter ClientKind).
	ClientHeader = "X-YT-Client"
)

// webClient reads ClientHeader: web → true; absent or plugin → false; any other value → 400 VALIDATION_FAILED
// (the enum of ClientKind), written to c.
func webClient(c *gin.Context) (web, ok bool) {
	switch v := c.GetHeader(ClientHeader); v {
	case "web":
		return true, true
	case "", "plugin":
		return false, true
	default:
		httpx.WriteError(c, yterr.Validation("客户端类型不正确",
			yterr.FieldError{Field: ClientHeader, Rule: "enum", Message: "只能是 web 或 plugin"}))
		return false, false
	}
}

// optionalRefresh reads an optional RefreshRequest body: no body, an empty object or an empty refresh_token give ""
// (cookie mode). A body that is not a JSON object is 400 VALIDATION_FAILED, written to c.
func optionalRefresh(c *gin.Context) (string, bool) {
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

// cookieToken is the value of the refresh cookie, "" when there is none.
func cookieToken(c *gin.Context) string {
	ck, err := c.Request.Cookie(RefreshCookie)
	if err != nil {
		return ""
	}
	return ck.Value
}

// refreshCookie is the cookie with exactly the five attributes of CI-O-012 (2): HttpOnly, Secure, SameSite=Strict,
// Path=/api/v1/auth, Max-Age. Secure stays on in every environment. It works over https://localhost (the Nginx
// gateway on 443) in every browser; Chrome and Firefox also keep it from http://localhost, Safari does not, and no
// browser keeps it over plain HTTP from a LAN address or another host name. Development uses the gateway.
func refreshCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: RefreshCookie, Value: value, Path: RefreshCookiePath, MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	}
}

// setRefreshCookie puts token into the cookie for its issued life (exp − iat, auth.refresh_ttl_days).
func setRefreshCookie(c *gin.Context, token string, life time.Duration) error {
	secs := int(life / time.Second)
	if secs <= 0 {
		return fmt.Errorf("refresh cookie: token without a lifetime")
	}
	http.SetCookie(c.Writer, refreshCookie(token, secs))
	return nil
}

// clearRefreshCookie expires the cookie (Max-Age=0, same name, path and attributes).
func clearRefreshCookie(c *gin.Context) { http.SetCookie(c.Writer, refreshCookie("", -1)) }

// refused reports whether err refuses the token or the account (401, 403): the cookie is then of no use and is
// cleared. A 5xx (Redis down → 503) keeps it, so a retry can still use it, and so can a later logout. A token that is
// already spent (errRefreshSpent) keeps it too: the loser of two concurrent refreshes with one cookie would otherwise
// delete the new cookie the winner set, if the browser applies the loser's answer last (CI-B-033 (4)).
func refused(err error) bool {
	if errors.Is(err, errRefreshSpent) {
		return false
	}
	var e *yterr.Error
	return errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

package authtest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// TestNfrSec_AdminGatesHelper: the test gates for admin routes behave like the real ones behind AdminOp — no token
// 401, a user token 403, an admin token without one of the operation's roles 403, with one 200 and the roles in the
// context — and an admin token is refused on a user route.
func TestNfrSec_AdminGatesHelper(t *testing.T) {
	gin.SetMode(gin.TestMode)
	roles := &authtest.Roles{}
	g := authtest.AdminGates(&authtest.Accounts{}, roles)
	e := gin.New()
	e.POST("/admin/api/v1/ledger/adjust", g.AdminOp("adminAdjust"), func(c *gin.Context) {
		c.String(http.StatusOK, "%v", auth.RolesFromContext(c.Request.Context()))
	})
	e.GET("/api/v1/me", g.Required(), func(c *gin.Context) { c.Status(http.StatusOK) })

	call := func(method, path, authz string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	id := ids.NewULID()
	const adjust = "/admin/api/v1/ledger/adjust"
	require.Equal(t, http.StatusUnauthorized, call(http.MethodPost, adjust, "").Code)
	require.Equal(t, http.StatusForbidden, call(http.MethodPost, adjust, authtest.UserToken(id)).Code, "user token")
	require.Equal(t, http.StatusForbidden, call(http.MethodPost, adjust, authtest.AdminToken(id)).Code, "no role")
	roles.Grant(id, auth.RoleOps)
	require.Equal(t, http.StatusForbidden, call(http.MethodPost, adjust, authtest.AdminToken(id)).Code, "wrong role")
	roles.Grant(id, auth.RoleFinance)
	w := call(http.MethodPost, adjust, authtest.AdminToken(id))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "[finance]", w.Body.String())
	require.Equal(t, http.StatusUnauthorized, call(http.MethodPost, adjust, "Bearer admin:not-a-ulid").Code)

	require.Equal(t, http.StatusOK, call(http.MethodGet, "/api/v1/me", authtest.UserToken(id)).Code)
	require.Equal(t, http.StatusUnauthorized, call(http.MethodGet, "/api/v1/me", authtest.AdminToken(id)).Code,
		"an admin token is not a user token")
}

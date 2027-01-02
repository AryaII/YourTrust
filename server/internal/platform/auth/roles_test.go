package auth

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// fakeRoles is a RoleSource: roles by user id; fail makes every read fail; calls counts the reads.
type fakeRoles struct {
	m     map[string][]Role
	fail  bool
	calls int
}

func (f *fakeRoles) Roles(_ context.Context, id string) ([]Role, error) {
	f.calls++
	if f.fail {
		return nil, errors.New("db down")
	}
	return f.m[id], nil
}

// roleEngine mounts GET /r behind mw; the handler answers 200 with the caller's id and the roles AdminOp put into the
// context, e.g. "01J…|ops,superadmin".
func roleEngine(mw gin.HandlerFunc) *gin.Engine {
	e := gin.New()
	e.GET("/r", mw, func(c *gin.Context) {
		p, _ := FromContext(c.Request.Context())
		var rs []string
		for _, r := range RolesFromContext(c.Request.Context()) {
			rs = append(rs, string(r))
		}
		c.String(http.StatusOK, p.UserID+"|"+strings.Join(rs, ","))
	})
	return e
}

// contractAdminRoles reads api/openapi.yaml: for every operation under /admin/api/v1 that needs a token, its x-roles,
// or AllRoles when it has none; the sign-in operations (security []) are returned in open.
func contractAdminRoles(t *testing.T) (ops map[string][]Role, open []string) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	ops = map[string][]Role{}
	for p, item := range doc.Paths.Map() {
		if !strings.HasPrefix(p, "/admin/api/v1/") {
			continue
		}
		for method, op := range item.Operations() {
			require.NotEmpty(t, op.OperationID, "%s %s has no operationId", method, p)
			if op.Security != nil && len(*op.Security) == 0 {
				open = append(open, op.OperationID)
				continue
			}
			raw, ok := op.Extensions["x-roles"]
			if !ok {
				ops[op.OperationID] = AllRoles
				continue
			}
			list, ok := raw.([]any)
			require.True(t, ok, "%s: x-roles is not a list: %#v", op.OperationID, raw)
			var rs []Role
			for _, v := range list {
				s, ok := v.(string)
				require.True(t, ok, "%s: x-roles entry %#v", op.OperationID, v)
				require.Contains(t, AllRoles, Role(s), "%s: x-roles names %q, not a role of AdminMe.roles", op.OperationID, s)
				rs = append(rs, Role(s))
			}
			ops[op.OperationID] = rs
		}
	}
	return ops, open
}

func sorted(rs []Role) []Role {
	out := slices.Clone(rs)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestNfrSec_AdminRoleTableMatchesContract pins operationRoles to the contract in both directions: every admin
// operation that needs a token is in the table with exactly its x-roles (all four roles when it has none), the table
// names nothing else, and the sign-in operations are not in it (they take no token).
func TestNfrSec_AdminRoleTableMatchesContract(t *testing.T) {
	ops, open := contractAdminRoles(t)
	require.NotEmpty(t, ops)
	for id, want := range ops {
		got, ok := OperationRoles(id)
		require.True(t, ok, "%s is an admin operation of api/openapi.yaml but not in operationRoles", id)
		require.Equal(t, sorted(want), sorted(got), "%s: roles differ from x-roles", id)
	}
	for id := range operationRoles {
		_, ok := ops[id]
		require.True(t, ok, "operationRoles has %s, which is not a token-guarded admin operation of the contract", id)
	}
	require.ElementsMatch(t, []string{"adminLogin", "adminVerify2fa", "adminRefresh"}, open, "the sign-in operations take no token")
	for _, id := range open {
		_, ok := OperationRoles(id)
		require.False(t, ok, "%s takes no token and must not be role-gated", id)
	}
	t.Logf("%d admin operations checked against x-roles", len(ops))
}

// TestNfrSec_AdminOp covers the role gate on one operation (adminPutConfig: ops, superadmin): the token step of Admin
// first (no token 401, a user token 403, a bad token 401, none of them reads roles), then the roles read per request.
func TestNfrSec_AdminOp(t *testing.T) {
	f := newGateFixture(t)
	src := &fakeRoles{m: map[string][]Role{}}
	f.gates.Roles = src
	e := roleEngine(f.gates.AdminOp("adminPutConfig"))

	require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, ""), "no token")
	require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, "Bearer "+f.valid), "a user-audience token")
	for name, h := range map[string]string{
		"expired admin token": "Bearer " + f.adminExpired,
		"forged":              "Bearer " + f.forged,
		"refresh as access":   "Bearer " + f.refresh,
		"revoked admin token": "Bearer " + f.adminRevoked,
		"empty header":        emptyHeader,
	} {
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, h), name)
	}
	require.Zero(t, src.calls, "a refused token costs no roles read")

	bearer := "Bearer " + f.adminTok
	require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, bearer), "an admin token whose account holds no role")
	for _, rs := range [][]Role{{RoleFinance}, {RoleModerator}, {RoleModerator, RoleFinance}} {
		src.m[f.admin] = rs
		require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, bearer), "roles %v may not change config", rs)
	}
	src.m[f.admin] = []Role{RoleOps}
	require.Equal(t, answer{200, f.admin + "|ops"}, get(t, e, bearer))
	src.m[f.admin] = []Role{RoleFinance, RoleSuperadmin}
	require.Equal(t, answer{200, f.admin + "|finance,superadmin"}, get(t, e, bearer), "all roles reach the handler")

	// a role taken away applies to the next request: roles are read every time, never from the token
	before := src.calls
	src.m[f.admin] = nil
	require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, bearer), "role revoked")
	require.Equal(t, before+1, src.calls, "one read per request")

	src.fail = true
	require.Equal(t, answer{500, "INTERNAL"}, get(t, e, bearer), "roles unreadable → not served")
}

// TestNfrSec_AdminOpNoAdminRoles: with NoAdminRoles (cmd/api until the roles table exists) every operation of the
// table refuses every admin token.
func TestNfrSec_AdminOpNoAdminRoles(t *testing.T) {
	f := newGateFixture(t)
	f.gates.Roles = NoAdminRoles{}
	for id := range operationRoles {
		e := roleEngine(f.gates.AdminOp(id))
		require.Equal(t, answer{403, "FORBIDDEN"}, get(t, e, "Bearer "+f.adminTok), id)
		require.Equal(t, answer{401, "UNAUTHENTICATED"}, get(t, e, ""), id)
	}
}

func TestNfrSec_AdminOpPanicsAtMount(t *testing.T) {
	f := newGateFixture(t)
	require.Panics(t, func() { f.gates.AdminOp("adminPutConfig") }, "no RoleSource")
	f.gates.Roles = NoAdminRoles{}
	require.Panics(t, func() { f.gates.AdminOp("adminLogin") }, "the sign-in takes no token")
	require.Panics(t, func() { f.gates.AdminOp("getMe") }, "not an admin operation")
	require.Panics(t, func() { AdminOp(nil, f.gates.User, NoAdminRoles{}, "adminMe") }, "no admin verifier")
	require.NotPanics(t, func() { f.gates.AdminOp("adminMe") })
}

func TestNfrSec_HasRoleAndCopies(t *testing.T) {
	require.True(t, HasRole([]Role{RoleOps}, RoleFinance, RoleOps))
	require.False(t, HasRole(nil, AllRoles...))
	require.False(t, HasRole([]Role{RoleOps}))

	rs, ok := OperationRoles("adminAdjust")
	require.True(t, ok)
	rs[0] = RoleOps
	again, _ := OperationRoles("adminAdjust")
	require.Equal(t, []Role{RoleFinance, RoleSuperadmin}, again, "OperationRoles returns a copy")

	in := []Role{RoleOps}
	ctx := WithRoles(context.Background(), in)
	in[0] = RoleSuperadmin
	require.Equal(t, []Role{RoleOps}, RolesFromContext(ctx), "WithRoles keeps a copy")
	require.Empty(t, RolesFromContext(context.Background()))
}

// TestNfrSec_PermittedOperations: AdminMe.permissions is exactly the operations whose roles meet the caller's (the
// same table as the gate), sorted; no role → none.
func TestNfrSec_PermittedOperations(t *testing.T) {
	require.Empty(t, PermittedOperations(nil))
	fin := PermittedOperations([]Role{RoleFinance})
	require.True(t, sort.StringsAreSorted(fin))
	require.Contains(t, fin, "adminAdjust")
	require.Contains(t, fin, "adminMe")
	require.NotContains(t, fin, "adminAuditLogs")
	require.NotContains(t, fin, "adminListConfig")
	for _, op := range fin {
		allowed, _ := OperationRoles(op)
		require.True(t, HasRole([]Role{RoleFinance}, allowed...), op)
	}
	require.Len(t, PermittedOperations([]Role{RoleSuperadmin}), len(operationRoles), "superadmin is in every x-roles")
	require.True(t, ValidRole(RoleOps))
	require.False(t, ValidRole("root"))
}

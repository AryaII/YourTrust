package auth

// roles.go: the role layer of the admin API (PRD 4.1 "后端对每个接口做 RBAC 校验", docs/conventions.md §7 "three-layer
// RBAC … checked in the handler layer by a single middleware"). The menu and action layers are this one gate, driven
// by one table (operationRoles = the x-roles of api/openapi.yaml, pinned by TestNfrSec_AdminRoleTableMatchesContract);
// the data layer (which fields a role sees, which approval type a role may file) is the handler's, with the caller's
// roles from RolesFromContext.

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gin-gonic/gin"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
)

// Role is an admin role (AdminMe.roles in api/openapi.yaml; 审核员、超管、财务、运营 in PRD 4.1).
type Role string

// The four admin roles.
const (
	RoleModerator  Role = "moderator"
	RoleSuperadmin Role = "superadmin"
	RoleFinance    Role = "finance"
	RoleOps        Role = "ops"
)

// AllRoles is every admin role, in the order of the contract's enum.
var AllRoles = []Role{RoleModerator, RoleSuperadmin, RoleFinance, RoleOps}

// operationRoles is who may call each operation of the admin API that needs a token: the operation's x-roles in
// api/openapi.yaml, and AllRoles for an operation without x-roles (adminMe, adminLogout: any admin account). The
// sign-in operations (adminLogin, adminVerify2fa, adminRefresh: security []) take no token and are not here. A test
// compares this table with the contract in both directions, so an operation added to the contract fails the build
// until it is here.
var operationRoles = map[string][]Role{
	"adminMe":     AllRoles,
	"adminLogout": AllRoles,

	"adminListTickets":    {RoleModerator, RoleSuperadmin},
	"adminGetTicket":      {RoleModerator, RoleSuperadmin},
	"adminClaimTicket":    {RoleModerator, RoleSuperadmin},
	"adminBatchClaim":     {RoleModerator, RoleSuperadmin},
	"adminBatchTransfer":  {RoleModerator, RoleSuperadmin},
	"adminTransferTicket": {RoleModerator, RoleSuperadmin},
	"adminEscalateTicket": {RoleModerator, RoleSuperadmin},
	"adminReleaseTicket":  {RoleModerator, RoleSuperadmin},
	"adminResolveTicket":  {RoleModerator, RoleSuperadmin},
	"adminViewReporter":   {RoleModerator, RoleSuperadmin},

	"adminListClaims":   {RoleModerator, RoleSuperadmin, RoleFinance, RoleOps},
	"adminListBounties": {RoleModerator, RoleSuperadmin, RoleFinance, RoleOps},
	"adminFoldClaim":    {RoleModerator, RoleSuperadmin},
	"adminRestoreClaim": {RoleModerator, RoleSuperadmin},

	"adminCreateApproval": {RoleSuperadmin, RoleFinance},
	"adminListApprovals":  {RoleSuperadmin, RoleFinance},
	"adminApprove":        {RoleSuperadmin, RoleFinance},
	"adminRejectApproval": {RoleSuperadmin, RoleFinance},

	"adminListArbitrations":   {RoleModerator, RoleSuperadmin},
	"adminReassignArbitrator": {RoleModerator, RoleSuperadmin},
	"adminListUsers":          {RoleModerator, RoleSuperadmin},
	"adminPenalizeUser":       {RoleModerator, RoleSuperadmin},

	"adminReconcile":      {RoleFinance, RoleSuperadmin},
	"adminAdjust":         {RoleFinance, RoleSuperadmin},
	"adminLedgerAccounts": {RoleFinance, RoleSuperadmin},
	"adminListFreezes":    {RoleFinance, RoleSuperadmin},
	"adminLiftFreeze":     {RoleFinance, RoleSuperadmin},

	"adminListConfig":     {RoleOps, RoleSuperadmin},
	"adminPutConfig":      {RoleOps, RoleSuperadmin},
	"adminConfigVersions": {RoleOps, RoleSuperadmin},
	"adminRollbackConfig": {RoleOps, RoleSuperadmin},

	"adminListAiTraces": {RoleOps, RoleSuperadmin},
	"adminGetAiTrace":   {RoleOps, RoleSuperadmin},
	"adminDisableAi":    {RoleOps, RoleSuperadmin},

	"adminAuditLogs": {RoleSuperadmin},
}

// OperationRoles returns the roles that may call operationID, and false for an operation the table does not have.
// The slice is a copy.
func OperationRoles(operationID string) ([]Role, bool) {
	r, ok := operationRoles[operationID]
	return slices.Clone(r), ok
}

// PermittedOperations returns, sorted, every operation of the admin API that an account with roles may call:
// AdminMe.permissions (CI-A-035 (3)), so the console hides what the gate would refuse. An account with no role gets
// none.
func PermittedOperations(roles []Role) []string {
	out := []string{}
	if len(roles) == 0 {
		return out
	}
	for op, allowed := range operationRoles {
		if HasRole(roles, allowed...) {
			out = append(out, op)
		}
	}
	slices.Sort(out)
	return out
}

// ValidRole reports whether r is one of the four admin roles.
func ValidRole(r Role) bool { return slices.Contains(AllRoles, r) }

// RoleSource reads the admin roles of an account. Roles can change at any time, so they are read on every request
// and never trusted from the token (docs/conventions.md §7). An account with no role is not an admin: an empty
// result, not an error. Called in the middleware, before any handler transaction is open.
type RoleSource interface {
	Roles(ctx context.Context, userID string) ([]Role, error)
}

// NoAdminRoles is the RoleSource while no account can hold a role (the roles table comes with the admin sign-in,
// CI-A-035): every admin operation answers 403 FORBIDDEN.
type NoAdminRoles struct{}

// Roles implements RoleSource.
func (NoAdminRoles) Roles(context.Context, string) ([]Role, error) { return nil, nil }

type rolesKey struct{}

// WithRoles stores the caller's admin roles in ctx (used by the middleware and by tests).
func WithRoles(ctx context.Context, roles []Role) context.Context {
	return context.WithValue(ctx, rolesKey{}, slices.Clone(roles))
}

// RolesFromContext returns the caller's admin roles, as AdminOp read them for this request (the handler's data-layer
// checks use them instead of reading again).
func RolesFromContext(ctx context.Context) []Role {
	r, _ := ctx.Value(rolesKey{}).([]Role)
	return slices.Clone(r)
}

// HasRole reports whether roles contains any of want.
func HasRole(roles []Role, want ...Role) bool {
	return slices.ContainsFunc(roles, func(r Role) bool { return slices.Contains(want, r) })
}

// AdminOp guards one operation of the admin API: everything Admin does (401 UNAUTHENTICATED without or with a bad
// token, 403 FORBIDDEN for a user-audience token, the per-user limit), then the roles of the caller from src: none of
// the operation's roles → 403 FORBIDDEN; a read error → the error (500, or 503 when the pool had no connection), the
// request is not served. On success the roles are in the request context (RolesFromContext).
//
// One middleware on purpose: the role check cannot be mounted without the token check, or before it. It panics at
// mount time for a nil verifier or source and for an operation the table does not have.
func AdminOp(admin, user Verifier, src RoleSource, operationID string) gin.HandlerFunc {
	if admin == nil || user == nil || src == nil {
		panic("auth.AdminOp: nil Verifier or RoleSource")
	}
	allowed, ok := operationRoles[operationID]
	if !ok {
		panic(fmt.Sprintf("auth.AdminOp: %q is not an operation of the admin API (operationRoles)", operationID))
	}
	return func(c *gin.Context) {
		p, ok := adminPrincipal(c, admin, user)
		if !ok {
			return
		}
		roles, err := src.Roles(c.Request.Context(), p.UserID)
		if err != nil {
			httpx.WriteError(c, fmt.Errorf("auth: admin roles: %w", err))
			return
		}
		if !HasRole(roles, allowed...) {
			httpx.WriteError(c, yterr.ErrForbidden.Wrap(errNoRole))
			return
		}
		setPrincipal(c, p)
		c.Request = c.Request.WithContext(WithRoles(c.Request.Context(), roles))
		c.Next()
	}
}

var errNoRole = errors.New("auth: the caller has none of the operation's admin roles")

// AdminOp is AdminOp(g.Admin, g.User, g.Roles, operationID): the gate of every contract operation of the admin API.
func (g Gates) AdminOp(operationID string) gin.HandlerFunc {
	return AdminOp(g.Admin, g.User, g.Roles, operationID)
}

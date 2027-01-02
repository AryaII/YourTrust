// Package authtest is for tests only: a Verifier whose token is the user id itself. Never wire it in cmd/.
package authtest

import (
	"context"
	"strings"
	"sync"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// Verifier accepts "Bearer <user ULID>" (kind human) or "Bearer ai:<user ULID>" (kind ai).
type Verifier struct{}

// Verify implements auth.Verifier.
func (Verifier) Verify(_ context.Context, token string) (auth.Principal, error) {
	kind := "human"
	if rest, ok := strings.CutPrefix(token, "ai:"); ok {
		kind, token = "ai", rest
	}
	if !ids.ValidULID(token) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	return auth.Principal{UserID: token, Kind: kind}, nil
}

// Accounts is an in-memory auth.AccountStatus: every account is "normal" unless Ban was called for it. Safe for
// concurrent use.
type Accounts struct{ banned sync.Map }

// Ban marks userID as banned.
func (a *Accounts) Ban(userID string) { a.banned.Store(userID, true) }

// Status implements auth.AccountStatus.
func (a *Accounts) Status(_ context.Context, userID string) (string, error) {
	if _, ok := a.banned.Load(userID); ok {
		return auth.StatusBanned, nil
	}
	return "normal", nil
}

// noAdmin rejects every admin token: module harnesses mount no admin route.
type noAdmin struct{}

func (noAdmin) Verify(context.Context, string) (auth.Principal, error) {
	return auth.Principal{}, auth.ErrInvalidToken
}

// Gates returns gates for module tests: the token Verifier above, no admin tokens, and accts for the ban state.
func Gates(accts *Accounts) auth.Gates {
	return auth.Gates{User: Verifier{}, Admin: noAdmin{}, Accounts: accts}
}

// ── Admin tokens with roles (CI-A-035, for the admin routes of every module) ──

// adminPrefix marks an admin-audience test token: "Bearer admin:<user ULID>". The user Verifier refuses it (not a
// ULID) and AdminVerifier refuses a bare ULID, so a user token on an admin route gets 403 FORBIDDEN and an admin token
// on a user route 401, as with the real verifiers.
const adminPrefix = "admin:"

// AdminToken is the Authorization header value of an admin token for userID: "Bearer admin:<userID>".
func AdminToken(userID string) string { return "Bearer " + adminPrefix + userID }

// UserToken is the Authorization header value of a user token for userID: "Bearer <userID>".
func UserToken(userID string) string { return "Bearer " + userID }

// AdminVerifier accepts "admin:<user ULID>" (kind human): the admin-audience counterpart of Verifier.
type AdminVerifier struct{}

// Verify implements auth.Verifier.
func (AdminVerifier) Verify(_ context.Context, token string) (auth.Principal, error) {
	id, ok := strings.CutPrefix(token, adminPrefix)
	if !ok || !ids.ValidULID(id) {
		return auth.Principal{}, auth.ErrInvalidToken
	}
	return auth.Principal{UserID: id, Kind: "human"}, nil
}

// Roles is an in-memory auth.RoleSource: an account has the roles Grant gave it (none by default). Safe for
// concurrent use.
type Roles struct {
	mu sync.Mutex
	m  map[string][]auth.Role
}

// Grant sets the admin roles of userID (replacing earlier ones); no roles = not an admin.
func (r *Roles) Grant(userID string, roles ...auth.Role) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string][]auth.Role{}
	}
	r.m[userID] = append([]auth.Role(nil), roles...)
}

// Roles implements auth.RoleSource.
func (r *Roles) Roles(_ context.Context, userID string) ([]auth.Role, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]auth.Role(nil), r.m[userID]...), nil
}

// AdminGates returns gates for module tests of admin routes: Gates(accts) plus AdminVerifier and roles, so a route
// mounted with g.AdminOp(operationId) answers 401 without a token, 403 to a user token or to an admin token without
// one of the operation's roles, and lets AdminToken(id) through once roles.Grant(id, …) gave it one.
//
//	roles := &authtest.Roles{}
//	g := authtest.AdminGates(&authtest.Accounts{}, roles)
//	roles.Grant(adminID, auth.RoleModerator)
//	req.Header.Set("Authorization", authtest.AdminToken(adminID))
func AdminGates(accts *Accounts, roles *Roles) auth.Gates {
	g := Gates(accts)
	g.Admin, g.Roles = AdminVerifier{}, roles
	return g
}

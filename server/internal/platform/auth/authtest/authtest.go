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

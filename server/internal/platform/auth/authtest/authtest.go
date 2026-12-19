// Package authtest is for tests only: a Verifier whose token is the user id itself. Never wire it in cmd/.
package authtest

import (
	"context"
	"strings"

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

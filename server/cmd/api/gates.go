package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// newGates builds the one auth.Gates of the API: the user and admin access-token verifiers (same key, aud user or
// admin, same revocation list) and the account-status reader for RequireActive. wire passes it to the modules.
//
// Both verifiers carry the per-user request limit (auth.Limited, ratelimit.user_per_minute, CI-A-009 (2b)) on lim,
// so every route that authenticates is limited, also the ones a module mounts with auth.Required(gates.User).
func newGates(cfg config.Config, pool *pgxpool.Pool, rdb *goredis.Client, nsp ns.NS, clk clock.Clock, log *slog.Logger,
	lim auth.RateLimiter) auth.Gates {
	p := params.New(pool, clk)
	return auth.Gates{
		User:     auth.Limited(userJWT(cfg, rdb, nsp, clk, log), auth.ActionUser, lim, p),
		Admin:    auth.Limited(adminJWT(cfg, rdb, nsp, clk, log), auth.ActionAdmin, lim, p),
		Accounts: sqlAccountStatus{Pool: pool},
		Roles:    roleSource(pool),
		Log:      log,
	}
}

// adminRoleSource overrides where AdminOp reads the caller's admin roles; nil (always, outside tests) means admin_roles
// through module adminauth (adminRoleReader), read on every request (CI-A-035 (3)). A variable only so that the route
// walk (admin_roles_integration_test.go) can grant roles per route; nothing else assigns it.
var adminRoleSource auth.RoleSource

func roleSource(pool *pgxpool.Pool) auth.RoleSource {
	if adminRoleSource != nil {
		return adminRoleSource
	}
	return adminRoleReader(pool)
}

// adminJWT is the access-token verifier of aud admin without the per-user limit. newGates wraps it in auth.Limited;
// adminLogout takes it bare, as logout takes userJWT.
func adminJWT(cfg config.Config, rdb *goredis.Client, nsp ns.NS, clk clock.Clock, log *slog.Logger) *auth.JWT {
	return &auth.JWT{Secret: []byte(cfg.JWTSecret), Audience: "admin", Redis: rdb, NS: nsp, Now: clk.Now, Log: log}
}

// userJWT is the access-token verifier of aud user without the per-user limit. newGates wraps it in auth.Limited;
// logout takes it bare (CI-O-012 (1)): a user whose bucket is full can still log out, and every other check of the
// token (signature, expiry, audience, revocation) stays.
func userJWT(cfg config.Config, rdb *goredis.Client, nsp ns.NS, clk clock.Clock, log *slog.Logger) *auth.JWT {
	return &auth.JWT{Secret: []byte(cfg.JWTSecret), Redis: rdb, NS: nsp, Now: clk.Now, Log: log}
}

// sqlAccountStatus is the temporary auth.AccountStatus: a read-only query on the users table, which belongs to module
// B. It lives in cmd/ (the composition root) so platform/auth never reads B's tables; replace it with B's
// account/api.go once that offers the status (CI-044, CI-B-001; same pattern as sqlDirectory).
//
// It reads on the pool. auth.RequireActive calls it in the middleware, before any handler transaction is open, so it
// never takes a second connection while a transaction holds one.
type sqlAccountStatus struct{ Pool *pgxpool.Pool }

var _ auth.AccountStatus = sqlAccountStatus{}

func (s sqlAccountStatus) Status(ctx context.Context, userID string) (string, error) {
	var status string
	err := s.Pool.QueryRow(ctx, `SELECT status FROM users WHERE id = $1`, userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", auth.ErrUnknownAccount
	}
	if err != nil {
		return "", fmt.Errorf("account status %s: %w", userID, err)
	}
	return status, nil
}

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/adminauth"
	"github.com/AryaII/yourtrust/server/internal/adminauth/adminauthdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// adminAuthDeps builds module adminauth (CI-A-035, A): the account data, the password check and the login lock come
// from module account through the adapters below, so adminauth never reads the users table or imports account.
func adminAuthDeps(cfg config.Config, pool *pgxpool.Pool, rdb *goredis.Client, nsp ns.NS, clk clock.Clock, log *slog.Logger,
	gates auth.Gates, ipLimit auth.RateLimiter) adminauth.Deps {
	// serve has refused to start on a bad key (checkAdminTOTPKey); here an error leaves the key nil and the sign-in
	// answers 503
	key, _, _ := cfg.AdminTOTPKeyBytes()
	return adminauth.Deps{
		Pool: pool, Redis: rdb, NS: nsp, Clock: clk, Gates: gates, Log: log, JWTSecret: []byte(cfg.JWTSecret), TOTPKey: key,
		Accounts:  sqlAdminAccounts{Pool: pool},
		Passwords: account.NewHasher(account.DefaultHashParams, runtime.GOMAXPROCS(0)),
		Guard: adminGuard{
			g: &account.LoginGuard{Redis: rdb, NS: nsp, Clock: clk, Log: log, Key: adminGuardKey([]byte(cfg.JWTSecret))},
			p: params.New(pool, clk),
		},
		IPLimit:        ipLimit,
		LogoutVerifier: adminJWT(cfg, rdb, nsp, clk, log),
	}
}

// adminRoleReader is the auth.RoleSource of the API: admin_roles through module adminauth, read on every request.
func adminRoleReader(pool *pgxpool.Pool) auth.RoleSource {
	return adminauth.RoleReader{Q: adminauthdb.New(pool)}
}

// adminGuardKey derives the HMAC key of the admin login lock's subjects from the JWT secret, apart from the user
// login's key (the subjects differ anyway: adminauth prefixes them with "admin:").
func adminGuardKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("yourtrust admin login-guard subject v1"))
	return m.Sum(nil)
}

// adminGuard adapts account.LoginGuard to adminauth.Guard with the login lock's parameters (auth.login_fail_limit,
// auth.login_fail_account_limit, auth.login_lock_minutes), read on the pool before the attempt.
type adminGuard struct {
	g *account.LoginGuard
	p *params.Reader
}

type adminAttempt struct {
	a account.Attempt
	l account.LoginLimits
}

func (a adminGuard) limits(ctx context.Context) (account.LoginLimits, error) {
	var v [3]int64
	for i, k := range []string{"auth.login_fail_limit", "auth.login_fail_account_limit", "auth.login_lock_minutes"} {
		n, err := a.p.Int(ctx, k)
		if err != nil {
			return account.LoginLimits{}, err
		}
		if n <= 0 {
			return account.LoginLimits{}, fmt.Errorf("config_params %q must be positive, got %d", k, n)
		}
		v[i] = n
	}
	return account.LoginLimits{Pair: v[0], Account: v[1], Lock: time.Duration(v[2]) * time.Minute}, nil
}

func (a adminGuard) Begin(ctx context.Context, subject, addr string) (adminauth.Attempt, time.Duration, bool, error) {
	l, err := a.limits(ctx)
	if err != nil {
		return nil, 0, false, err
	}
	at, retry, locked := a.g.Begin(ctx, subject, addr, l)
	return adminAttempt{a: at, l: l}, retry, locked, nil
}

func (a adminGuard) Failed(ctx context.Context, at adminauth.Attempt) (time.Duration, bool) {
	x := at.(adminAttempt)
	return a.g.Failed(ctx, x.a, x.l)
}

func (a adminGuard) Succeeded(ctx context.Context, at adminauth.Attempt) {
	a.g.Succeeded(ctx, at.(adminAttempt).a)
}

// sqlAdminAccounts is adminauth.Accounts: a read-only query on the users table, which belongs to module B. It lives in
// cmd/ (the composition root), as sqlAccountStatus does, until account/api.go offers these reads. It reads on the
// pool; adminauth calls it before it opens a transaction.
type sqlAdminAccounts struct{ Pool *pgxpool.Pool }

var _ adminauth.Accounts = sqlAdminAccounts{}

func scanAdminAccount(row pgx.Row) (adminauth.Account, error) {
	var a adminauth.Account
	err := row.Scan(&a.ID, &a.Nickname, &a.Kind, &a.Status, &a.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminauth.Account{}, adminauth.ErrNoAccount
	}
	if err != nil {
		return adminauth.Account{}, fmt.Errorf("admin account: %w", err)
	}
	return a, nil
}

// ByLogin finds by e-mail (the caller has lower-cased it) when login holds "@", else by phone.
func (s sqlAdminAccounts) ByLogin(ctx context.Context, login string) (adminauth.Account, error) {
	if strings.Contains(login, "@") {
		return scanAdminAccount(s.Pool.QueryRow(ctx,
			`SELECT id, nickname, kind, status, COALESCE(password_hash, '') FROM users WHERE email = $1`, login))
	}
	return scanAdminAccount(s.Pool.QueryRow(ctx,
		`SELECT id, nickname, kind, status, COALESCE(password_hash, '') FROM users WHERE phone = $1`, login))
}

func (s sqlAdminAccounts) ByID(ctx context.Context, id string) (adminauth.Account, error) {
	return scanAdminAccount(s.Pool.QueryRow(ctx,
		`SELECT id, nickname, kind, status, COALESCE(password_hash, '') FROM users WHERE id = $1`, id))
}

package adminauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/adminauth/adminauthdb"
	"github.com/AryaII/yourtrust/server/internal/platform/audit"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles of the module; cmd/api builds them.
type Deps struct {
	Pool      *pgxpool.Pool
	Redis     *goredis.Client // challenges and the jti denylist: required (without it sign-in, refresh and logout answer 503)
	NS        ns.NS
	Clock     clock.Clock
	Gates     auth.Gates // adminLogout and adminMe: AdminOp
	Log       *slog.Logger
	JWTSecret []byte    // YT_JWT_SECRET, the key auth.JWT verifies with
	TOTPKey   []byte    // YT_ADMIN_TOTP_KEY (config.AdminTOTPKeyBytes); another length: sign-in answers 503
	Accounts  Accounts  // users, through module account (cmd/api)
	Passwords Passwords // argon2id verification (module account's Hasher, through cmd/api)
	Guard     Guard     // the login lock (module account's LoginGuard, through cmd/api)
	// IPLimit limits adminLogin and adminVerify2fa to auth.ip_per_minute per client address each (as login and
	// register); nil: no limit (module tests).
	IPLimit auth.RateLimiter
	// LogoutVerifier checks the admin access token of adminLogout without the per-user request limit, so an admin whose
	// bucket is full can still log out (as logout, CI-O-012 (1)); nil: Gates.Admin.
	LogoutVerifier auth.Verifier
}

// NewService builds the service from d.
func NewService(d Deps) *Service {
	sealer, err := NewSealer(d.TOTPKey)
	if err != nil {
		sealer = nil
	}
	log := d.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{
		q: adminauthdb.New(d.Pool), pool: d.Pool, accounts: d.Accounts, passwords: d.Passwords, guard: d.Guard,
		sealer: sealer, tokens: &tokens{secret: d.JWTSecret, clock: d.Clock},
		revoked: &revocations{redis: d.Redis, ns: d.NS}, challenges: &challenges{redis: d.Redis, ns: d.NS},
		params: params.New(d.Pool, d.Clock), clock: d.Clock, log: log,
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	svc := NewService(d)
	h := &handlers{svc: svc, ipLimit: d.IPLimit}
	logoutV := d.LogoutVerifier
	if logoutV == nil {
		logoutV = d.Gates.Admin
	}
	return httpx.Module{Name: "adminauth", Register: func(r *httpx.Routes) {
		h.routes(r, d.Gates, auth.AdminOp(logoutV, d.Gates.User, d.Gates.Roles, "adminLogout"))
	}}
}

// ── api admin-create (CI-A-035 (1)) ──

// ErrAlreadyAdmin: admin-create was run for an account that has an admin role already.
var ErrAlreadyAdmin = errors.New("the account is an admin already")

// ErrNotHuman: admin accounts are human (UTrust AI can never be one).
var ErrNotHuman = errors.New("an admin account must be a human account")

// Grant is one run of `api admin-create`: make the existing account acct an admin with roles, granted by nobody
// (granted_by NULL: the host's operator), with a fresh TOTP secret. createdAccount says whether the same run created
// the account (for the audit line). login is the account's e-mail or phone, the label in the authenticator app.
type Grant struct {
	Account        Account
	Login          string
	Roles          []auth.Role
	CreatedAccount bool
}

// CreateAdmin grants the roles and enrols the second factor in one transaction, with its audit line, and returns the
// otpauth:// link to show once. It refuses an account that has a role already, an AI account and an unknown role.
func CreateAdmin(ctx context.Context, pool *pgxpool.Pool, key []byte, g Grant) (otpauthURI string, err error) {
	if g.Account.Kind != "human" {
		return "", ErrNotHuman
	}
	if len(g.Roles) == 0 {
		return "", errors.New("at least one role")
	}
	for _, r := range g.Roles {
		if !auth.ValidRole(r) {
			return "", fmt.Errorf("unknown role %q (moderator, superadmin, finance, ops)", r)
		}
	}
	roles := slices.Clone(g.Roles)
	slices.Sort(roles)
	roles = slices.Compact(roles)
	sealer, err := NewSealer(key)
	if err != nil {
		return "", err
	}
	secret, err := newSecret()
	if err != nil {
		return "", err
	}
	defer clear(secret)
	sealed, err := sealer.Seal(g.Account.ID, secret)
	if err != nil {
		return "", err
	}
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		q := adminauthdb.New(tx)
		if err := q.LockAdminCreate(ctx, g.Account.ID); err != nil { // two runs for one account: one after the other
			return err
		}
		have, err := q.ListRoles(ctx, g.Account.ID)
		if err != nil {
			return err
		}
		if len(have) > 0 {
			return ErrAlreadyAdmin
		}
		for _, r := range roles {
			if _, err := q.GrantRole(ctx, adminauthdb.GrantRoleParams{UserID: g.Account.ID, Role: string(r)}); err != nil {
				return err
			}
		}
		if err := q.PutSecondFactor(ctx, adminauthdb.PutSecondFactorParams{UserID: g.Account.ID, SecretEnc: sealed}); err != nil {
			return err
		}
		// devices trusted in an earlier admin period of the account are not trusted in this one
		now := time.Now().UTC()
		revoked, err := q.RevokeAllDevices(ctx, adminauthdb.RevokeAllDevicesParams{UserID: g.Account.ID, Now: now})
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "admin_create", TargetType: "user", TargetID: g.Account.ID,
			Detail: map[string]any{"roles": roles, "created_account": g.CreatedAccount, "devices_revoked": revoked}})
	})
	if err != nil {
		return "", err
	}
	return OTPAuthURI(secret, g.Login), nil
}

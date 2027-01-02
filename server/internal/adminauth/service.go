package adminauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/adminauth/adminauthdb"
	"github.com/AryaII/yourtrust/server/internal/platform/audit"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Errors of the admin sign-in. INVALID_CREDENTIALS is one answer for an unknown account, a wrong password and an
// account that is not an admin (no account enumeration).
var (
	errBadCreds  = yterr.New(http.StatusUnauthorized, oapi.INVALIDCREDENTIALS, "账号或密码错误")
	errBadCode   = yterr.New(http.StatusUnauthorized, oapi.INVALIDCREDENTIALS, "验证码错误")
	errChallenge = yterr.New(http.StatusUnauthorized, oapi.UNAUTHENTICATED, "登录验证已失效，请重新输入账号和密码")
	errLocked    = yterr.New(http.StatusTooManyRequests, oapi.LOGINLOCKED, "登录失败次数过多，账号已锁定，请稍后再试")
	errUntrusted = yterr.New(http.StatusForbidden, oapi.UNTRUSTEDDEVICE, "设备未被信任：请勾选“信任此设备”后重新输入验证码")
)

// maxDevices is the number of live trusted devices per admin (CI-A-035 (2) (a)). Enrolling one more revokes the
// oldest live one (a drafting choice waiting for the owner, CI-O-017 (2)).
const maxDevices = 5

// Account is what this module needs of a users row. users belongs to module account; cmd/api adapts it.
type Account struct {
	ID, Nickname string
	Kind         string // human | ai
	Status       string // normal | banned | restricted | muted
	PasswordHash string // argon2id; "" when the account has none
}

// ErrNoAccount is returned by Accounts when no account matches.
var ErrNoAccount = errors.New("no such account")

// Accounts reads accounts on the pool, never inside a transaction of this module.
type Accounts interface {
	// ByLogin finds the account by e-mail (already lower-case) or phone.
	ByLogin(ctx context.Context, login string) (Account, error)
	ByID(ctx context.Context, id string) (Account, error)
}

// Passwords verifies a password against its stored hash; encoded "" must still cost one hash (timing) and say false.
type Passwords interface {
	Verify(ctx context.Context, password, encoded string) (bool, error)
}

// Attempt is one admitted sign-in attempt of a Guard.
type Attempt any

// Guard is the login lock (auth.login_fail_limit, auth.login_lock_minutes, auth.login_fail_account_limit): attempts
// are counted when they start. cmd/api adapts the account module's LoginGuard; the subjects of this module carry the
// prefix "admin:", so admin sign-in failures are counted apart from the user login of the same account.
type Guard interface {
	Begin(ctx context.Context, subject, addr string) (a Attempt, retry time.Duration, locked bool, err error)
	Failed(ctx context.Context, a Attempt) (retry time.Duration, locked bool)
	Succeeded(ctx context.Context, a Attempt)
}

// Service implements the five admin-auth operations (CI-A-035 (2), (5)).
type Service struct {
	q          *adminauthdb.Queries // on the pool
	pool       *pgxpool.Pool
	accounts   Accounts
	passwords  Passwords
	guard      Guard
	sealer     *Sealer // nil: no valid key (sign-in answers 503)
	tokens     *tokens
	revoked    *revocations
	challenges *challenges
	params     *params.Reader
	clock      clock.Clock
	log        *slog.Logger
}

// settings are the config_params of the sign-in, read before any transaction.
type settings struct {
	accessTTL, refreshTTL, deviceTTL time.Duration
}

func (s *Service) settings(ctx context.Context) (settings, error) {
	var v [3]int64
	for i, k := range []string{"auth.access_ttl_minutes", "auth.admin_refresh_ttl_hours", "auth.admin_trusted_device_days"} {
		n, err := s.params.Int(ctx, k)
		if err != nil {
			return settings{}, err
		}
		if n <= 0 {
			return settings{}, fmt.Errorf("config_params %q must be positive, got %d", k, n)
		}
		v[i] = n
	}
	return settings{accessTTL: time.Duration(v[0]) * time.Minute, refreshTTL: time.Duration(v[1]) * time.Hour,
		deviceTTL: time.Duration(v[2]) * 24 * time.Hour}, nil
}

// Roles reads the admin roles of userID from admin_roles, on the pool (auth.RoleSource for AdminOp).
func (s *Service) Roles(ctx context.Context, userID string) ([]auth.Role, error) {
	return RoleReader{Q: s.q}.Roles(ctx, userID)
}

// RoleReader is the auth.RoleSource of the API: admin_roles, read on every admin request (docs/conventions.md §7).
type RoleReader struct{ Q *adminauthdb.Queries }

// Roles implements auth.RoleSource.
func (r RoleReader) Roles(ctx context.Context, userID string) ([]auth.Role, error) {
	rs, err := r.Q.ListRoles(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("admin roles: %w", err)
	}
	out := make([]auth.Role, 0, len(rs))
	for _, x := range rs {
		out = append(out, auth.Role(x))
	}
	return out, nil
}

// addrSubject is the lock key of a client address: IPv4, or the IPv6 /64 (as the user login counts).
func addrSubject(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a = a.Unmap(); a.Is4() {
		return a.String()
	}
	if p, err := a.WithZone("").Prefix(64); err == nil {
		return p.String()
	}
	return a.String()
}

func lockedErr(retry time.Duration) *yterr.Error {
	secs := max(int64((retry+time.Second-1)/time.Second), 1)
	return errLocked.WithHeader("Retry-After", strconv.FormatInt(secs, 10))
}

// deviceHash is what admin_devices.token_hash stores: SHA-256 of the device token as sent.
func deviceHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Login is step 1 (adminLogin): the password. deviceToken is the token of this device from the cookie or the body
// ("" = none); ip is the client address.
func (s *Service) Login(ctx context.Context, login, password, deviceToken, ip string) (oapi.AdminLoginStep1, error) {
	login = strings.TrimSpace(login)
	if login == "" || password == "" || utf8.RuneCountInString(password) > 64 || utf8.RuneCountInString(login) > 254 {
		return oapi.AdminLoginStep1{}, yterr.Validation("请输入账号和密码",
			yterr.FieldError{Field: "account", Rule: "required", Message: "请输入邮箱或手机号和密码"})
	}
	if strings.Contains(login, "@") {
		login = strings.ToLower(login)
	}
	if s.sealer == nil {
		return oapi.AdminLoginStep1{}, yterr.ErrUnavailable.Wrap(ErrSealKey)
	}
	acct, err := s.accounts.ByLogin(ctx, login)
	found := err == nil
	if err != nil && !errors.Is(err, ErrNoAccount) {
		return oapi.AdminLoginStep1{}, err
	}
	subject := "admin:acct:" + login
	if found {
		subject = "admin:user:" + acct.ID
	}
	at, retry, locked, err := s.guard.Begin(ctx, subject, addrSubject(ip))
	if err != nil {
		return oapi.AdminLoginStep1{}, err
	}
	if locked {
		return oapi.AdminLoginStep1{}, lockedErr(retry)
	}
	ok, err := s.passwords.Verify(ctx, password, acct.PasswordHash)
	if err != nil {
		return oapi.AdminLoginStep1{}, err
	}
	admin := false
	if ok && found && acct.Kind == "human" {
		if admin, err = s.isAdmin(ctx, acct.ID); err != nil {
			return oapi.AdminLoginStep1{}, err
		}
	}
	if !admin { // a wrong password, an unknown account and a non-admin look the same, and all count
		if retry, locked := s.guard.Failed(ctx, at); locked {
			return oapi.AdminLoginStep1{}, lockedErr(retry)
		}
		s.log.InfoContext(ctx, "admin sign-in refused at step 1", "reason", "invalid_credentials")
		return oapi.AdminLoginStep1{}, errBadCreds
	}
	s.guard.Succeeded(ctx, at)
	if acct.Status == auth.StatusBanned {
		return oapi.AdminLoginStep1{}, yterr.ErrAccountBanned
	}
	deviceID := ""
	if deviceToken != "" && len(deviceToken) <= 64 {
		id, err := s.q.LiveDeviceByHash(ctx, adminauthdb.LiveDeviceByHashParams{
			TokenHash: deviceHash(deviceToken), UserID: acct.ID, Now: s.clock.Now()})
		switch {
		case err == nil:
			deviceID = id
		case !errors.Is(err, pgx.ErrNoRows):
			return oapi.AdminLoginStep1{}, err
		}
	}
	cid, err := s.challenges.create(ctx, challenge{userID: acct.ID, deviceID: deviceID})
	if err != nil {
		return oapi.AdminLoginStep1{}, yterr.ErrUnavailable.Wrap(err)
	}
	return oapi.AdminLoginStep1{ChallengeId: cid, DeviceTrusted: deviceID != ""}, nil
}

// isAdmin: the account has an admin role and an enrolled second factor (without one no code can ever match).
func (s *Service) isAdmin(ctx context.Context, userID string) (bool, error) {
	roles, err := s.q.ListRoles(ctx, userID)
	if err != nil || len(roles) == 0 {
		return false, err
	}
	return s.q.HasSecondFactor(ctx, userID)
}

// SignIn is the result of step 2 or of a refresh: the pair, the refresh token's expiry (the cookie's Max-Age) and,
// at enrolment, the new device token.
type SignIn struct {
	Pair        oapi.AdminTokenPair
	RefreshExp  time.Time
	DeviceToken string        // "" unless this sign-in enrolled the device
	DeviceTTL   time.Duration // the device cookie's Max-Age
}

var errWrongCode = errors.New("wrong code")

var codeRe = regexp.MustCompile(`^[0-9]{6}$`)

// Verify is step 2 (adminVerify2fa): the TOTP code, and the device enrolment when the device is not trusted.
func (s *Service) Verify(ctx context.Context, challengeID, code string, trustDevice bool, ip string) (SignIn, error) {
	var f []yterr.FieldError
	if challengeID == "" {
		f = append(f, yterr.FieldError{Field: "challenge_id", Rule: "required", Message: "缺少登录验证编号"})
	}
	if !codeRe.MatchString(code) {
		f = append(f, yterr.FieldError{Field: "code", Rule: "pattern", Message: "验证码为 6 位数字"})
	}
	if len(f) > 0 {
		return SignIn{}, yterr.Validation("验证码格式不正确", f...)
	}
	if s.sealer == nil {
		return SignIn{}, yterr.ErrUnavailable.Wrap(ErrSealKey)
	}
	cfg, err := s.settings(ctx)
	if err != nil {
		return SignIn{}, err
	}
	ch, err := s.challenges.attempt(ctx, challengeID)
	if errors.Is(err, errNoChallenge) {
		return SignIn{}, errChallenge
	}
	if err != nil {
		return SignIn{}, yterr.ErrUnavailable.Wrap(err)
	}
	acct, roles, err := s.current(ctx, ch.userID)
	if errors.Is(err, ErrNoAccount) || (err == nil && len(roles) == 0) {
		s.endChallenge(ctx, challengeID)
		return SignIn{}, errChallenge // the account lost its last role (or vanished) since step 1
	}
	if err != nil {
		return SignIn{}, err // a read failed: the challenge stays (this attempt is counted)
	}
	if acct.Status == auth.StatusBanned {
		s.endChallenge(ctx, challengeID)
		return SignIn{}, yterr.ErrAccountBanned
	}
	// The codes of one admin are counted by the login lock too (its own subject, the same parameters), so a fresh
	// challenge per five guesses does not buy more guesses: at most auth.login_fail_account_limit codes per account
	// and lock window reach the check, whatever the number of challenges and addresses.
	at, retry, locked, err := s.guard.Begin(ctx, "admin:2fa:user:"+acct.ID, addrSubject(ip))
	if err != nil {
		return SignIn{}, err
	}
	if locked {
		return SignIn{}, lockedErr(retry)
	}

	now := s.clock.Now()
	var deviceToken, deviceID string
	enrolled := false
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		row, err := q.LockSecondFactor(ctx, acct.ID) // serialises the sign-ins of one admin: one code, one sign-in
		if errors.Is(err, pgx.ErrNoRows) {
			return errChallenge
		}
		if err != nil {
			return err
		}
		secret, err := s.sealer.Open(acct.ID, row.SecretEnc)
		if err != nil {
			return fmt.Errorf("admin totp secret of %s: %w", acct.ID, err)
		}
		st, ok := matchStep(secret, code, now, row.LastUsedStep)
		clear(secret)
		if !ok {
			return errWrongCode
		}
		trusted := false
		if ch.deviceID != "" {
			if trusted, err = q.DeviceIsLive(ctx, adminauthdb.DeviceIsLiveParams{ID: ch.deviceID, UserID: acct.ID, Now: now}); err != nil {
				return err
			}
		}
		if !trusted && !trustDevice {
			return errUntrusted // the code is not used up: the admin may send it again with trust_device
		}
		if n, err := q.UseStep(ctx, adminauthdb.UseStepParams{UserID: acct.ID, Step: st}); err != nil || n != 1 {
			return errors.Join(errors.New("admin totp: step not recorded"), err)
		}
		deviceID = ch.deviceID
		if !trusted {
			if deviceToken, deviceID, err = s.enrol(ctx, tx, q, acct.ID, now, cfg.deviceTTL, ip); err != nil {
				return err
			}
			enrolled = true
		}
		return audit.Write(ctx, tx, audit.Entry{ActorID: acct.ID, Action: "adminVerify2fa", TargetType: "user",
			TargetID: acct.ID, IP: ip, At: now,
			Detail: map[string]any{"device_id": deviceID, "device_enrolled": enrolled, "roles": roles}})
	})
	switch {
	case errors.Is(err, errWrongCode):
		if ch.attempt >= maxWrongCodes {
			s.endChallenge(ctx, challengeID)
		}
		s.log.InfoContext(ctx, "admin sign-in refused at step 2", "reason", "wrong_code", "user_id", acct.ID)
		if retry, locked := s.guard.Failed(ctx, at); locked {
			return SignIn{}, lockedErr(retry)
		}
		return SignIn{}, errBadCode
	case errors.Is(err, errUntrusted):
		s.guard.Succeeded(ctx, at) // the code was right
		return SignIn{}, errUntrusted
	case errors.Is(err, errChallenge):
		s.endChallenge(ctx, challengeID)
		return SignIn{}, errChallenge
	case err != nil:
		return SignIn{}, err
	}
	s.guard.Succeeded(ctx, at)
	s.endChallenge(ctx, challengeID)
	refreshExp := now.Add(cfg.refreshTTL)
	out, err := s.issue(acct, roles, cfg.accessTTL, refreshExp)
	if err != nil {
		return SignIn{}, err
	}
	out.DeviceToken, out.DeviceTTL = deviceToken, cfg.deviceTTL
	return out, nil
}

// enrol trusts this device (CI-A-035 (2) (a)): at most maxDevices live devices, the oldest live ones revoked to make
// room. Runs under the admin_second_factors row lock, so two enrolments of one admin count in turn.
func (s *Service) enrol(ctx context.Context, tx pgx.Tx, q *adminauthdb.Queries, userID string, now time.Time,
	life time.Duration, ip string) (token, id string, err error) {
	live, err := q.LiveDevices(ctx, adminauthdb.LiveDevicesParams{UserID: userID, Now: now})
	if err != nil {
		return "", "", err
	}
	var revoked []string
	for i := 0; len(live)-i >= maxDevices; i++ {
		if _, err := q.RevokeDevice(ctx, adminauthdb.RevokeDeviceParams{ID: live[i], Now: &now}); err != nil {
			return "", "", err
		}
		revoked = append(revoked, live[i])
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", errors.New("admin device: no random token")
	}
	token, id = base64.RawURLEncoding.EncodeToString(raw), ids.NewULID()
	exp := now.Add(life)
	if err := q.InsertDevice(ctx, adminauthdb.InsertDeviceParams{ID: id, UserID: userID, TokenHash: deviceHash(token),
		CreatedAt: now, ExpiresAt: exp}); err != nil {
		return "", "", err
	}
	detail := map[string]any{"expires_at": exp.UTC().Format(time.RFC3339)}
	if len(revoked) > 0 {
		detail["revoked_device_ids"] = revoked
	}
	return token, id, audit.Write(ctx, tx, audit.Entry{ActorID: userID, Action: "adminVerify2fa", TargetType: "admin_device",
		TargetID: id, IP: ip, At: now, Detail: detail})
}

func (s *Service) endChallenge(ctx context.Context, id string) {
	if err := s.challenges.end(ctx, id); err != nil {
		s.log.WarnContext(ctx, "admin sign-in: challenge not deleted, it expires by itself", "err", err.Error())
	}
}

// current reads the account and its roles now (both on the pool, before any transaction).
func (s *Service) current(ctx context.Context, userID string) (Account, []auth.Role, error) {
	acct, err := s.accounts.ByID(ctx, userID)
	if err != nil {
		return Account{}, nil, err
	}
	roles, err := s.Roles(ctx, userID)
	return acct, roles, err
}

// issue signs a pair. The access token never outlives the refresh token, so nothing signed here is valid past the
// sign-in's auth.admin_refresh_ttl_hours.
func (s *Service) issue(acct Account, roles []auth.Role, accessTTL time.Duration, refreshExp time.Time) (SignIn, error) {
	if left := refreshExp.Sub(s.clock.Now().Truncate(time.Second)).Truncate(time.Second); left < accessTTL {
		accessTTL = max(left, time.Second)
	}
	p, err := s.tokens.issue(acct.ID, accessTTL, refreshExp)
	if err != nil {
		return SignIn{}, err
	}
	return SignIn{RefreshExp: refreshExp, Pair: oapi.AdminTokenPair{AccessToken: p.access, RefreshToken: p.refresh,
		ExpiresIn: int(p.accessTTL / time.Second), Admin: adminMe(acct, roles)}}, nil
}

// Refresh rotates an admin refresh token (adminRefresh) with the grace of refreshToken; the new token keeps the
// expiry of the sign-in. The account and its roles are read again: banned → 403 ACCOUNT_BANNED, no role left → 403
// FORBIDDEN, and both revoke the token.
func (s *Service) Refresh(ctx context.Context, token string) (SignIn, error) {
	info, err := s.tokens.parseRefresh(token)
	if err != nil {
		return SignIn{}, yterr.ErrUnauthenticated
	}
	cfg, err := s.settings(ctx)
	if err != nil {
		return SignIn{}, err
	}
	acct, roles, err := s.current(ctx, info.userID)
	if errors.Is(err, ErrNoAccount) {
		return SignIn{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return SignIn{}, err
	}
	now := s.clock.Now()
	if acct.Status == auth.StatusBanned || len(roles) == 0 {
		if err := s.revoked.revoke(ctx, info.jti, now, info.exp); err != nil {
			return SignIn{}, yterr.ErrUnavailable.Wrap(err)
		}
		if acct.Status == auth.StatusBanned {
			return SignIn{}, yterr.ErrAccountBanned
		}
		return SignIn{}, yterr.ErrForbidden
	}
	first, usedAt, err := s.revoked.consume(ctx, info.jti, now, info.exp)
	if err != nil {
		return SignIn{}, yterr.ErrUnavailable.Wrap(err)
	}
	if !first && !inGrace(now, usedAt) {
		return SignIn{}, yterr.ErrUnauthenticated.Wrap(errRefreshSpent)
	}
	return s.issue(acct, roles, cfg.accessTTL, info.exp)
}

// Logout revokes the caller's access token and, when it is a valid admin refresh token of the same admin, the refresh
// token. An invalid or foreign refresh token is ignored. The trusted device stays trusted.
func (s *Service) Logout(ctx context.Context, userID, accessToken, refreshToken string) error {
	now := s.clock.Now()
	a, err := s.tokens.parseAccess(accessToken)
	if err != nil || a.userID != userID {
		return yterr.ErrUnauthenticated
	}
	if err := s.revoked.revoke(ctx, a.jti, now, a.exp); err != nil {
		return yterr.ErrUnavailable.Wrap(err)
	}
	if r, err := s.tokens.parseRefresh(refreshToken); err == nil && r.userID == userID {
		if err := s.revoked.revoke(ctx, r.jti, now, r.exp); err != nil {
			return yterr.ErrUnavailable.Wrap(err)
		}
	}
	return nil
}

// Me is adminMe: the caller and the roles AdminOp read for this request.
func (s *Service) Me(ctx context.Context, userID string, roles []auth.Role) (oapi.AdminMe, error) {
	acct, err := s.accounts.ByID(ctx, userID)
	if errors.Is(err, ErrNoAccount) {
		return oapi.AdminMe{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return oapi.AdminMe{}, err
	}
	return adminMe(acct, roles), nil
}

// menus maps each menu of the console to the operation that opens it (its list): a menu is shown when the caller
// may call that operation. One table for a4's navigation; permissions (the operation ids) drive the buttons.
var menus = []struct{ key, op string }{
	{"tickets", "adminListTickets"},
	{"claims", "adminListClaims"},
	{"bounties", "adminListBounties"},
	{"arbitrations", "adminListArbitrations"},
	{"users", "adminListUsers"},
	{"approvals", "adminListApprovals"},
	{"ledger", "adminLedgerAccounts"},
	{"config", "adminListConfig"},
	{"ai", "adminListAiTraces"},
	{"audit", "adminAuditLogs"},
}

func adminMe(acct Account, roles []auth.Role) oapi.AdminMe {
	me := oapi.AdminMe{Id: acct.ID, Nickname: acct.Nickname, Roles: []oapi.AdminMeRoles{}, Menus: []string{},
		Permissions: auth.PermittedOperations(roles)}
	for _, r := range roles {
		me.Roles = append(me.Roles, oapi.AdminMeRoles(r))
	}
	for _, m := range menus {
		if allowed, ok := auth.OperationRoles(m.op); ok && auth.HasRole(roles, allowed...) {
			me.Menus = append(me.Menus, m.key)
		}
	}
	return me
}

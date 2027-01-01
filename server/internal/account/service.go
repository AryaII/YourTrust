package account

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Errors of this module. Wording from PRD 13.3 (E37, E38, E40, E41); INVALID_CREDENTIALS has no spec text.
var (
	errEmailTaken    = yterr.New(http.StatusConflict, oapi.EMAILTAKEN, "该邮箱已注册")
	errPhoneTaken    = yterr.New(http.StatusConflict, oapi.PHONETAKEN, "该手机号已注册")
	errNicknameTaken = yterr.New(http.StatusConflict, oapi.NICKNAMETAKEN, "该昵称已被使用，请换一个")
	errBadCreds      = yterr.New(http.StatusUnauthorized, oapi.INVALIDCREDENTIALS, "账号或密码错误")
	errBanned        = yterr.New(http.StatusForbidden, oapi.ACCOUNTBANNED, "账号已被封禁")
	errLocked        = yterr.New(http.StatusTooManyRequests, oapi.LOGINLOCKED, "登录失败次数过多，账号已锁定，请稍后再试")
)

// Service implements register, login, refresh, logout and getMe. None of them opens a transaction: each write is
// one statement, and every config_params value is read before the first write, so a request never holds one pool
// connection while waiting for a second.
type Service struct {
	Q       *accountdb.Queries // on the pool
	Pool    *pgxpool.Pool      // the hand-written settings queries (settings.go)
	Hasher  *Hasher
	Tokens  *Tokens
	Revoked *Revocations
	Guard   *LoginGuard
	Params  *params.Reader
	Clock   clock.Clock
	Log     *slog.Logger
	Reviews ReviewCounts        // switchArbitrator (FR-AC-6); NoReviewCounts when not wired
	Authors AuthorCounts        // getUserProfile (FR-AC-7); NoAuthorCounts when not wired
	Pending PendingArbitrations // UserMe.pending_arbitrations (FR-AC-7); nil: the field is absent
	Unread  UnreadNotifications // UserMe.unread_notifications (FR-AC-5); nil: the field is absent
	Ratings ServiceRatings      // PublicProfile.service_rating (FR-BT-8); nil: the field is absent
	// createCertification (FR-AC-2, CI-B-030)
	Detail        *DetailSealer // nil: no valid key (createCertification answers 503)
	CertMaterials CertMaterials // NoCertMaterials when not wired
	Tickets       CertTickets   // NoCertTickets until the back office exists
}

// authConfig is the config_params of this module (seed 0002: auth.*).
type authConfig struct {
	accessTTL, refreshTTL time.Duration
	login                 LoginLimits // auth.login_fail_limit, auth.login_fail_account_limit, auth.login_lock_minutes
}

func (s *Service) config(ctx context.Context) (authConfig, error) {
	var v [5]int64
	for i, k := range []string{"auth.access_ttl_minutes", "auth.refresh_ttl_days", "auth.login_fail_limit", "auth.login_lock_minutes",
		"auth.login_fail_account_limit"} {
		n, err := s.Params.Int(ctx, k)
		if err != nil {
			return authConfig{}, err
		}
		if n <= 0 {
			return authConfig{}, fmt.Errorf("config_params %q must be positive, got %d", k, n)
		}
		v[i] = n
	}
	return authConfig{
		accessTTL: time.Duration(v[0]) * time.Minute, refreshTTL: time.Duration(v[1]) * 24 * time.Hour,
		login: LoginLimits{Pair: v[2], Account: v[4], Lock: time.Duration(v[3]) * time.Minute},
	}, nil
}

// RegisterInput is the decoded body of POST /auth/register; pointers are nil when the field is absent.
type RegisterInput struct {
	Nickname, Password, Channel string
	Email, Phone                *string
}

var (
	nicknameRe = regexp.MustCompile(`^[\p{Han}A-Za-z0-9_]{2,20}$`) // PRD 13.3: 2–20 chars, CJK, letters, digits, _
	phoneRe    = regexp.MustCompile(`^1[0-9]{10}$`)
)

// validEmail: printable ASCII only, one address, no display name, a dot in the domain, at most 254 characters.
// ASCII only also keeps Go's strings.ToLower and PostgreSQL's lower() in agreement (CHECK email = lower(email)).
func validEmail(e string) bool {
	if e == "" || len(e) > 254 {
		return false
	}
	for i := 0; i < len(e); i++ {
		if e[i] <= ' ' || e[i] > '~' {
			return false
		}
	}
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e || a.Name != "" {
		return false
	}
	at := strings.LastIndexByte(e, '@')
	return at > 0 && strings.Contains(e[at+1:], ".") && !strings.HasSuffix(e, ".")
}

// validPassword: 8–64 characters with at least one ASCII letter and one ASCII digit (E39; "字母和数字" read as
// A–Z/a–z and 0–9, CI-043). Other characters are allowed in the rest of the password.
func validPassword(p string) bool {
	n := utf8.RuneCountInString(p)
	if n < 8 || n > 64 {
		return false
	}
	var letter, digit bool
	for _, r := range p {
		letter = letter || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		digit = digit || (r >= '0' && r <= '9')
	}
	return letter && digit
}

// validate normalises in (trim; email lower-case) and returns E39 field errors.
func (in *RegisterInput) validate() *yterr.Error {
	var f []yterr.FieldError
	in.Nickname = strings.TrimSpace(in.Nickname)
	if !nicknameRe.MatchString(in.Nickname) {
		f = append(f, yterr.FieldError{Field: "nickname", Rule: "nickname", Message: "昵称为 2 到 20 个字，只能包含中英文、数字和下划线"})
	}
	if in.Email != nil {
		e := strings.ToLower(strings.TrimSpace(*in.Email))
		in.Email = &e
		if e == "" {
			in.Email = nil
		} else if !validEmail(e) {
			f = append(f, yterr.FieldError{Field: "email", Rule: "email", Message: "邮箱格式不正确"})
		}
	}
	if in.Phone != nil {
		p := strings.TrimSpace(*in.Phone)
		in.Phone = &p
		if p == "" {
			in.Phone = nil
		} else if !phoneRe.MatchString(p) {
			f = append(f, yterr.FieldError{Field: "phone", Rule: "phone", Message: "请输入 11 位大陆手机号"})
		}
	}
	if in.Email == nil && in.Phone == nil && !hasField(f, "email") && !hasField(f, "phone") {
		f = append(f, yterr.FieldError{Field: "email", Rule: "email_or_phone", Message: "邮箱和手机号至少填写一个"})
	}
	if !validPassword(in.Password) {
		f = append(f, yterr.FieldError{Field: "password", Rule: "password", Message: "密码为 8 到 64 位，且须包含字母和数字"})
	}
	if in.Channel != "plugin" && in.Channel != "web" {
		f = append(f, yterr.FieldError{Field: "channel", Rule: "enum", Message: "注册渠道不正确"})
	}
	if len(f) > 0 {
		return yterr.Validation("注册信息不符合要求", f...)
	}
	return nil
}

func hasField(f []yterr.FieldError, name string) bool {
	for _, e := range f {
		if e.Field == name {
			return true
		}
	}
	return false
}

// Register creates the account and logs it in (PRD 13.3: registration logs in automatically). Uniqueness is
// decided by the unique indexes, not by a read before the insert, so two racing registrations cannot both win.
func (s *Service) Register(ctx context.Context, in RegisterInput) (oapi.TokenPair, error) {
	if verr := in.validate(); verr != nil {
		return oapi.TokenPair{}, verr
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	hash, err := s.Hasher.Hash(ctx, in.Password)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	u := accountdb.User{ID: ids.NewULID(), Nickname: in.Nickname, Email: in.Email, Phone: in.Phone, PasswordHash: &hash, Kind: "human", Status: "normal"}
	u.CreatedAt, err = s.Q.CreateUser(ctx, accountdb.CreateUserParams{
		ID: u.ID, Nickname: u.Nickname, Email: u.Email, Phone: u.Phone, PasswordHash: u.PasswordHash,
	})
	if err != nil {
		if db.HasCode(err, db.CodeUniqueViolation) {
			switch db.ConstraintName(err) {
			case "uq_users_email":
				return oapi.TokenPair{}, errEmailTaken
			case "uq_users_phone":
				return oapi.TokenPair{}, errPhoneTaken
			case "uq_users_nickname_lower":
				return oapi.TokenPair{}, errNicknameTaken
			}
		}
		return oapi.TokenPair{}, err
	}
	return s.issue(ctx, u, cfg)
}

// Login checks the two-level lock of the account and the client address addr (clientSubject), then the password,
// then the account status (a banned account is reported only to someone who knows its password, E41).
func (s *Service) Login(ctx context.Context, account, password, addr string) (oapi.TokenPair, error) {
	account = strings.TrimSpace(account)
	if account == "" || password == "" || utf8.RuneCountInString(password) > 64 || utf8.RuneCountInString(account) > 254 {
		return oapi.TokenPair{}, yterr.Validation("请输入账号和密码",
			yterr.FieldError{Field: "account", Rule: "required", Message: "请输入邮箱或手机号和密码"})
	}
	if strings.Contains(account, "@") {
		account = strings.ToLower(account)
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	var u accountdb.User
	if strings.Contains(account, "@") {
		u, err = s.Q.GetUserByEmail(ctx, &account)
	} else {
		u, err = s.Q.GetUserByPhone(ctx, &account)
	}
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oapi.TokenPair{}, err
	}
	// one counter per account, whether it is reached by email or phone; unknown identifiers are counted by name
	subject := "acct:" + account
	if found {
		subject = "user:" + u.ID
	}
	at, retry, locked := s.Guard.Begin(ctx, subject, addr, cfg.login)
	if locked {
		return oapi.TokenPair{}, lockedErr(retry)
	}
	stored := ""
	if found && u.PasswordHash != nil {
		stored = *u.PasswordHash
	}
	ok, err := s.Hasher.Verify(ctx, password, stored)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	if !ok {
		if retry, locked := s.Guard.Failed(ctx, at, cfg.login); locked {
			return oapi.TokenPair{}, lockedErr(retry) // E40: the limit-th failure locks (the pair or the account) and answers 429
		}
		return oapi.TokenPair{}, errBadCreds
	}
	s.Guard.Succeeded(ctx, at)
	if u.Status == "banned" {
		return oapi.TokenPair{}, errBanned
	}
	return s.issue(ctx, u, cfg)
}

func lockedErr(retry time.Duration) *yterr.Error {
	secs := int64((retry + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return errLocked.WithHeader("Retry-After", strconv.FormatInt(secs, 10))
}

// Refresh rotates a refresh token: the presented one goes on the denylist, marked with the time of its first use, and
// a new pair is issued. Grace (CI-O-014): the same token presented again within refreshGrace (10 s) of that first use
// gets another new pair, so a refresh whose answer never reached the client (a reload, a closed page, a dropped
// connection, or a request cancelled after the mark, whose reads then fail) does not sign the user out. Requests at
// the same moment therefore all succeed, each with its own pair. Later than 10 s, or after logout revoked the token:
// 401 (errRefreshSpent). A banned user is refused before the denylist is touched, inside the grace time too.
// Revocation cannot be checked without Redis, so refresh then fails closed with 503 (an access token, by contrast,
// fails open in auth.JWT: it lives at most 15 minutes).
func (s *Service) Refresh(ctx context.Context, token string) (oapi.TokenPair, error) {
	p, err := s.Tokens.ParseRefresh(token)
	if err != nil {
		return oapi.TokenPair{}, yterr.ErrUnauthenticated
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	u, err := s.Q.GetUserByID(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.TokenPair{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return oapi.TokenPair{}, err
	}
	if u.Status == "banned" {
		return oapi.TokenPair{}, errBanned
	}
	now := s.Clock.Now()
	first, usedAt, err := s.Revoked.Consume(ctx, p.JTI, now, p.Exp)
	if err != nil {
		return oapi.TokenPair{}, yterr.ErrUnavailable.Wrap(err)
	}
	if !first && !inGrace(now, usedAt) {
		return oapi.TokenPair{}, yterr.ErrUnauthenticated.Wrap(errRefreshSpent) // used too long ago, or logged out
	}
	return s.issue(ctx, u, cfg)
}

// inGrace: a refresh used the token at usedAt (zero: logout revoked it, no grace) and now is at most refreshGrace
// later (CI-O-014). The grace is counted from the first use; a presentation inside it does not move the start.
// usedAt comes from the clock of the instance that first used the token, so with several API instances the grace is
// 10 s plus or minus their clock skew; a negative difference (the other clock ahead) counts as inside it.
func inGrace(now, usedAt time.Time) bool {
	return !usedAt.IsZero() && now.Sub(usedAt) <= refreshGrace
}

// errRefreshSpent is the cause of the 401 for a refresh token that is already on the denylist and out of its grace
// time (used by a refresh more than refreshGrace ago, or logged out). Cookie mode keeps the cookie on it: when two tabs refresh with one cookie, the
// loser's answer must not delete the cookie the winner just set (review of CI-O-012 (2), CI-B-033 (4)).
var errRefreshSpent = errors.New("refresh token already used")

// Logout revokes the access token it was called with and, when it is a valid refresh token of the same user, the
// refresh token. An invalid or foreign refresh token is ignored (logout always ends the caller's session).
func (s *Service) Logout(ctx context.Context, userID, accessToken, refreshToken string) error {
	now := s.Clock.Now()
	a, err := s.Tokens.ParseAccess(accessToken)
	if err != nil || a.UserID != userID {
		return yterr.ErrUnauthenticated
	}
	if err := s.Revoked.Revoke(ctx, a.JTI, now, a.Exp); err != nil {
		return yterr.ErrUnavailable.Wrap(err)
	}
	if r, err := s.Tokens.ParseRefresh(refreshToken); err == nil && r.UserID == userID {
		if err := s.Revoked.Revoke(ctx, r.JTI, now, r.Exp); err != nil {
			return yterr.ErrUnavailable.Wrap(err)
		}
	}
	return nil
}

// Me returns the caller's account. A banned account gets 403 ACCOUNT_BANNED (roles and bans are read from the
// database, never from the token: docs/conventions.md §7).
func (s *Service) Me(ctx context.Context, userID string) (oapi.UserMe, error) {
	u, err := s.Q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.UserMe{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return oapi.UserMe{}, err
	}
	if u.Status == "banned" {
		return oapi.UserMe{}, errBanned
	}
	return s.me(ctx, u)
}

// me reads the reputation and approved certifications of u (two reads on the pool, no transaction).
func (s *Service) me(ctx context.Context, u accountdb.User) (oapi.UserMe, error) {
	reps, err := s.Q.ListReputation(ctx, u.ID)
	if err != nil {
		return oapi.UserMe{}, err
	}
	certs, err := s.Q.ListApprovedCertifications(ctx, u.ID)
	if err != nil {
		return oapi.UserMe{}, err
	}
	me := userMe(u, reps, certs)
	me.PendingAsArbitrator, me.PendingAsParty, me.PendingArbitrations = s.pending(ctx, u.ID)
	me.UnreadNotifications = s.unread(ctx, u.ID)
	return me, nil
}

// unread is UserMe.unread_notifications: nil (absent, read as 0) when module notification is not wired or its read
// failed (logged; like pending, the red dot is not worth failing login or getMe for).
func (s *Service) unread(ctx context.Context, userID string) *int {
	if s.Unread == nil {
		return nil
	}
	n, err := s.Unread.UnreadNotifications(ctx, userID)
	if err != nil {
		if s.Log != nil {
			s.Log.WarnContext(ctx, "unread notifications unavailable", "user_id", userID, "err", err.Error())
		}
		return nil
	}
	v := int(max(n, 0))
	return &v
}

// pending is UserMe.pending_as_arbitrator, pending_as_party and pending_arbitrations (their sum, CI-C-017 (5)): all
// three nil (absent, read as 0) when module arbitration is not wired or its read failed (logged; the red dot is not
// worth failing login or getMe for).
func (s *Service) pending(ctx context.Context, userID string) (asArbitrator, asParty, total *int) {
	if s.Pending == nil {
		return nil, nil, nil
	}
	p, err := s.Pending.PendingArbitrations(ctx, userID)
	if err != nil {
		if s.Log != nil {
			s.Log.WarnContext(ctx, "pending arbitrations unavailable", "user_id", userID, "err", err.Error())
		}
		return nil, nil, nil
	}
	a, b := max(p.AsArbitrator, 0), max(p.AsParty, 0)
	sum := a + b
	return &a, &b, &sum
}

func (s *Service) issue(ctx context.Context, u accountdb.User, cfg authConfig) (oapi.TokenPair, error) {
	me, err := s.me(ctx, u)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	p, err := s.Tokens.Issue(u.ID, u.Kind, cfg.accessTTL, cfg.refreshTTL)
	if err != nil {
		return oapi.TokenPair{}, err
	}
	return oapi.TokenPair{AccessToken: p.Access, RefreshToken: p.Refresh, ExpiresIn: int(p.AccessTTL / time.Second), User: me}, nil
}

// domains is the Domain enum of api/openapi.yaml in its order. Every user has a score in every domain; a domain
// without a user_domain_reputation row is at the initial 0 (PRD 13.3).
var domains = []oapi.Domain{
	oapi.DomainLivelihood, oapi.DomainHealth, oapi.DomainTechnology, oapi.DomainFinance, oapi.DomainEducation,
	oapi.DomainCultureSports, oapi.DomainPolitics, oapi.DomainRuleOfLaw, oapi.DomainOther,
}

// allDomains is the score in every domain, in the order of the Domain enum (0 where there is no row).
func allDomains(reps []accountdb.ListReputationRow) []oapi.Reputation {
	score := map[string]int{}
	for _, r := range reps {
		score[r.Domain] = int(r.Score)
	}
	rep := make([]oapi.Reputation, 0, len(domains))
	for _, d := range domains {
		rep = append(rep, oapi.Reputation{Domain: d, Score: score[string(d)]})
	}
	return rep
}

func userMe(u accountdb.User, reps []accountdb.ListReputationRow, certs []accountdb.ListApprovedCertificationsRow) oapi.UserMe {
	rep := allDomains(reps)
	type cert = struct {
		Domain *oapi.Domain                  `json:"domain"`
		Type   oapi.UserMeCertificationsType `json:"type"`
	}
	cs := make([]cert, 0, len(certs))
	for _, c := range certs {
		var d *oapi.Domain
		if c.Domain != "" {
			v := oapi.Domain(c.Domain)
			d = &v
		}
		cs = append(cs, cert{Domain: d, Type: oapi.UserMeCertificationsType(c.Type)})
	}
	return oapi.UserMe{
		Id: u.ID, Nickname: u.Nickname, Kind: oapi.UserMeKind(u.Kind), IsReviewer: u.IsReviewer, IsArbitrator: u.IsArbitrator,
		EmailMasked: maskEmail(u.Email), PhoneMasked: maskPhone(u.Phone), Reputation: rep, Certifications: &cs,
		CreatedAt: u.CreatedAt.UTC(),
	}
}

// maskEmail keeps the first character of the local part and the domain: a***@example.com.
func maskEmail(e *string) *string {
	if e == nil {
		return nil
	}
	at := strings.LastIndexByte(*e, '@')
	if at < 1 {
		m := "***"
		return &m
	}
	r, _ := utf8.DecodeRuneInString(*e)
	m := string(r) + "***" + (*e)[at:]
	return &m
}

// maskPhone keeps the first 3 and last 4 digits: 138****1234.
func maskPhone(p *string) *string {
	if p == nil {
		return nil
	}
	if len(*p) != 11 {
		m := "***"
		return &m
	}
	m := (*p)[:3] + "****" + (*p)[7:]
	return &m
}

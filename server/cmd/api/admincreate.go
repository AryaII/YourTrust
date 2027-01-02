package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/adminauth"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

const adminCreateUsage = `usage: api admin-create (-email <e-mail> | -phone <phone>) [-nickname <nickname>] -role <role> [-role <role> …]
  roles: moderator, superadmin, finance, ops
  A new account reads its password from the first line of stdin (8 to 64 characters, letters and digits); -nickname is
  then required. An existing account that is not an admin yet keeps its password and gets the roles.
  Prints the otpauth:// link of the new TOTP secret once: scan it with an authenticator app, then sign in.`

// roleFlags collects the repeated -role flag.
type roleFlags []auth.Role

func (r *roleFlags) String() string { return fmt.Sprint(*r) }
func (r *roleFlags) Set(v string) error {
	*r = append(*r, auth.Role(strings.TrimSpace(v)))
	return nil
}

// adminCreate is `api admin-create` (CI-A-035 (1)): the only way to make the first admin. It runs on the host (or in
// the server container) by the owner; nobody becomes an admin by registering. The account is created through module
// account's own registration (same validation and password hashing); the roles and the TOTP secret through adminauth,
// in one transaction with the audit line. The otpauth link goes to out, never to the log.
func adminCreate(ctx context.Context, cfg config.Config, log *slog.Logger, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("admin-create", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	email := fs.String("email", "", "")
	phone := fs.String("phone", "", "")
	nickname := fs.String("nickname", "", "")
	var roles roleFlags
	fs.Var(&roles, "role", "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || (*email == "") == (*phone == "") || len(roles) == 0 {
		return errors.New(adminCreateUsage)
	}
	for _, r := range roles {
		if !auth.ValidRole(r) {
			return fmt.Errorf("unknown role %q\n%s", r, adminCreateUsage)
		}
	}
	key, warn, err := cfg.AdminTOTPKeyBytes()
	if err != nil {
		return err
	}
	if warn != "" {
		log.Warn(warn)
	}
	pool, err := db.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	return createAdmin(ctx, pool, cfg.JWTSecret, key, adminCreateInput{
		email: strings.ToLower(strings.TrimSpace(*email)), phone: strings.TrimSpace(*phone),
		nickname: *nickname, roles: roles, password: in,
	}, out)
}

type adminCreateInput struct {
	email, phone, nickname string
	roles                  []auth.Role
	password               io.Reader // read only when the account is new
}

func createAdmin(ctx context.Context, pool *pgxpool.Pool, jwtSecret string, key []byte, in adminCreateInput, out io.Writer) error {
	login := in.email
	if login == "" {
		login = in.phone
	}
	accts := sqlAdminAccounts{Pool: pool}
	acct, err := accts.ByLogin(ctx, login)
	created := false
	switch {
	case errors.Is(err, adminauth.ErrNoAccount):
		if strings.TrimSpace(in.nickname) == "" {
			return errors.New("a new account needs -nickname")
		}
		if jwtSecret == "" {
			return errors.New("YT_JWT_SECRET is not set")
		}
		pw, err := bufio.NewReader(in.password).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read the password from stdin: %w", err)
		}
		pw = strings.TrimRight(pw, "\r\n")
		reg := account.RegisterInput{Nickname: in.nickname, Password: pw, Channel: "web"}
		if in.email != "" {
			reg.Email = &in.email
		} else {
			reg.Phone = &in.phone
		}
		svc := account.NewService(account.Deps{Pool: pool, Clock: clock.Real{}, JWTSecret: []byte(jwtSecret)})
		if _, err := svc.Register(ctx, reg); err != nil {
			return fmt.Errorf("create the account: %w", err)
		}
		if acct, err = accts.ByLogin(ctx, login); err != nil {
			return err
		}
		created = true
	case err != nil:
		return err
	}
	uri, err := adminauth.CreateAdmin(ctx, pool, key, adminauth.Grant{Account: acct, Login: login, Roles: in.roles, CreatedAccount: created})
	if err != nil {
		return err
	}
	verb := "existing account"
	if created {
		verb = "new account"
	}
	_, err = fmt.Fprintf(out, "admin %s (%s) is an admin with roles %v (%s).\n"+
		"Scan this link with an authenticator app now; it is shown once and never logged:\n%s\n",
		acct.ID, login, in.roles, verb, uri)
	return err
}

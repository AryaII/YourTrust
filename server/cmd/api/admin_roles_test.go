package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/adminauth"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

// TestNfrSec_AdminRoleSourceIsTable: the API reads admin roles from admin_roles through module adminauth on every
// request (CI-A-035 (3)); the override exists for the route walk only and is nil otherwise.
func TestNfrSec_AdminRoleSourceIsTable(t *testing.T) {
	require.Nil(t, adminRoleSource)
	_, ok := roleSource(nil).(adminauth.RoleReader)
	require.True(t, ok, "roleSource must be adminauth.RoleReader outside tests")
}

// TestNfrSec_ServeChecksAdminTOTPKey: serve refuses to start without a valid YT_ADMIN_TOTP_KEY outside dev and ci,
// warns once in dev, never prints the value, and checks before it opens the database.
func TestNfrSec_ServeChecksAdminTOTPKey(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	require.NoError(t, checkAdminTOTPKey(config.Config{}, log))
	require.Equal(t, 1, strings.Count(buf.String(), `"level":"WARN"`))
	require.Contains(t, buf.String(), "YT_ADMIN_TOTP_KEY")
	require.NotContains(t, buf.String(), config.DevAdminTOTPKey)

	buf.Reset()
	require.Error(t, checkAdminTOTPKey(config.Config{Production: true}, log))
	bad := "c2hvcnQta2V5" // gitleaks:allow
	err := checkAdminTOTPKey(config.Config{AdminTOTPKey: bad}, log)
	require.Error(t, err)
	require.NotContains(t, err.Error(), bad)
	good := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) // gitleaks:allow
	require.NoError(t, checkAdminTOTPKey(config.Config{Production: true, AdminTOTPKey: good}, log))
	require.Empty(t, buf.String())

	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	s := string(src)
	serve := s[strings.Index(s, "func serve("):]
	require.Less(t, strings.Index(serve, "checkAdminTOTPKey(cfg, log)"), strings.Index(serve, "db.Open("))
}

// TestNfrSec_AdminCreateUsage: admin-create refuses a call without exactly one of -email and -phone, without a role or
// with an unknown role, before it touches the database.
func TestNfrSec_AdminCreateUsage(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	for _, args := range [][]string{
		{},
		{"-email", "a@b.cn"},
		{"-role", "ops"},
		{"-email", "a@b.cn", "-phone", "13800000000", "-role", "ops"},
		{"-email", "a@b.cn", "-role", "root"},
		{"-email", "a@b.cn", "-role", "ops", "extra"},
	} {
		var out bytes.Buffer
		err := adminCreate(context.Background(), config.Config{PGDSN: "postgres://invalid"}, log, args, strings.NewReader(""), &out)
		require.Error(t, err, "%v", args)
		require.Contains(t, err.Error(), "usage: api admin-create", "%v", args)
		require.Empty(t, out.String())
	}
}

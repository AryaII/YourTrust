package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

func TestCheckSecretsLength(t *testing.T) {
	ok := strings.Repeat("k", MinSecretBytes)
	short := strings.Repeat("k", MinSecretBytes-1)

	require.NoError(t, checkSecrets(config.Config{JWTSecret: ok, GatewaySecret: ok + "more"}))

	cases := map[string]config.Config{
		"both empty":    {},
		"jwt empty":     {GatewaySecret: ok},
		"gateway empty": {JWTSecret: ok},
		"jwt short":     {JWTSecret: short, GatewaySecret: ok},
		"gateway short": {JWTSecret: ok, GatewaySecret: short},
	}
	for name, c := range cases {
		err := checkSecrets(c)
		require.Error(t, err, name)
	}

	err := checkSecrets(config.Config{JWTSecret: short, GatewaySecret: "x"})
	require.ErrorContains(t, err, "YT_JWT_SECRET (31 bytes)")
	require.ErrorContains(t, err, "YT_GATEWAY_SECRET (1 bytes)")
	require.NotContains(t, err.Error(), short, "the value itself is never reported")

	// multi-byte characters count in bytes, not characters: 11 Chinese characters = 33 bytes
	require.NoError(t, checkSecrets(config.Config{JWTSecret: strings.Repeat("密", 11), GatewaySecret: ok}))
}

// AI_SERVICE_TOKEN (CI-B-012 (3)): empty is allowed (every internal request is refused); set but shorter than
// 32 bytes refuses to start, reporting only the name and the length.
func TestCheckSecretsInternalToken(t *testing.T) {
	ok := strings.Repeat("k", MinSecretBytes)
	short := strings.Repeat("t", MinSecretBytes-1)
	base := config.Config{JWTSecret: ok, GatewaySecret: ok}

	require.NoError(t, checkSecrets(base), "empty token is allowed")
	withToken := base
	withToken.AIServiceToken = ok
	require.NoError(t, checkSecrets(withToken))

	withToken.AIServiceToken = short
	err := checkSecrets(withToken)
	require.ErrorContains(t, err, "AI_SERVICE_TOKEN (31 bytes)")
	require.NotContains(t, err.Error(), short, "the value itself is never reported")

	withToken.AIServiceToken = " "
	require.ErrorContains(t, checkSecrets(withToken), "AI_SERVICE_TOKEN (1 bytes)", "a blank token is set, not empty")
}

// CI compose-smoke starts the stack with the placeholders of .env.example, so they must pass the same check.
func TestEnvExamplePlaceholdersAreLongEnough(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("..", "..", "..", ".env.example"))
	require.NoError(t, err)
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, found := strings.Cut(sc.Text(), "="); found && !strings.HasPrefix(k, "#") {
			vals[k] = v
		}
	}
	require.NoError(t, sc.Err())
	require.NotEmpty(t, vals["AI_SERVICE_TOKEN"], "compose requires AI_SERVICE_TOKEN")
	cfg := config.Config{JWTSecret: vals["YT_JWT_SECRET"], GatewaySecret: vals["YT_GATEWAY_SECRET"],
		AIServiceToken: vals["AI_SERVICE_TOKEN"]}
	require.NoError(t, checkSecrets(cfg))
}

// TestFR_AC_2_ServeChecksCertDetailKey (CI-B-030 (2)): with an empty YT_CERT_DETAIL_KEY serve logs one WARN in dev
// or ci and refuses to start in production; a bad value refuses everywhere; neither the log nor the error carries
// the value; serve calls the check before it opens the database.
func TestFR_AC_2_ServeChecksCertDetailKey(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	require.NoError(t, checkCertDetailKey(config.Config{}, log))
	require.Equal(t, 1, strings.Count(buf.String(), `"level":"WARN"`))
	require.Contains(t, buf.String(), "YT_CERT_DETAIL_KEY")
	require.NotContains(t, buf.String(), config.DevCertDetailKey)

	buf.Reset()
	require.Error(t, checkCertDetailKey(config.Config{Production: true}, log))
	bad := "c2hvcnQta2V5" // gitleaks:allow
	err := checkCertDetailKey(config.Config{CertDetailKey: bad}, log)
	require.Error(t, err)
	require.NotContains(t, err.Error(), bad)
	good := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) // gitleaks:allow
	require.NoError(t, checkCertDetailKey(config.Config{Production: true, CertDetailKey: good}, log))
	require.Empty(t, buf.String())

	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	s := string(src)
	serve := s[strings.Index(s, "func serve("):]
	require.Less(t, strings.Index(serve, "checkCertDetailKey(cfg, log)"), strings.Index(serve, "db.Open("))
}

// TestNfrGw_ServeChecksMinIOPublicURL: serve logs a WARN for an empty YT_MINIO_PUBLIC_URL outside production and
// refuses to start in production (config.CheckMinIOPublicURL has the full table).
func TestNfrGw_ServeChecksMinIOPublicURL(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	require.NoError(t, checkMinIOPublicURL(config.Config{}, log))
	require.Contains(t, buf.String(), `"level":"WARN"`)
	require.Contains(t, buf.String(), "YT_MINIO_PUBLIC_URL")

	buf.Reset()
	require.Error(t, checkMinIOPublicURL(config.Config{Production: true}, log))
	require.NoError(t, checkMinIOPublicURL(config.Config{Production: true, MinIOPublicURL: "https://yt.example"}, log))
	require.Empty(t, buf.String())

	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(src), "if err := checkMinIOPublicURL(cfg, log); err != nil {")
}

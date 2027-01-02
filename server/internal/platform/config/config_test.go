package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadDefaults(t *testing.T) {
	c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "postgres://x"}))
	require.NoError(t, err)
	require.Equal(t, ":8080", c.HTTPAddr)
	require.Equal(t, []string{"localhost:9092"}, c.KafkaBrokers)
	require.Equal(t, 15*time.Second, c.ShutdownTimeout)
}

// CI-O-010: YT_METRICS_ADDR is empty (off) by default and, unlike YT_DEBUG_ADDR, accepted in production.
func TestMetrics_MetricsAddrAllowedInEveryEnv(t *testing.T) {
	c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x"}))
	require.NoError(t, err)
	require.Empty(t, c.MetricsAddr)
	for _, e := range []string{"dev", "ci", "prod", ""} {
		c, err := load("worker", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_METRICS_ADDR": " :9100 "}))
		require.NoError(t, err, e)
		require.Equal(t, ":9100", c.MetricsAddr, e)
	}
}

func TestLoadRequiresDSN(t *testing.T) {
	_, err := load("api-server", env(nil))
	require.Error(t, err)
}

func TestLoadBrokersAndDurations(t *testing.T) {
	c, err := load("worker", env(map[string]string{
		"YT_PG_DSN": "x", "YT_KAFKA_BROKERS": "a:1, b:2,", "YT_SHUTDOWN_TIMEOUT": "3", "YT_READY_TIMEOUT": "500ms",
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"a:1", "b:2"}, c.KafkaBrokers)
	require.Equal(t, 3*time.Second, c.ShutdownTimeout)
	require.Equal(t, 500*time.Millisecond, c.ReadyTimeout)
}

// CI-B-012 (3): AI_SERVICE_TOKEN is read into Config (its length is checked by the api binary's checkSecrets).
func TestLoadInternalToken(t *testing.T) {
	c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x"}))
	require.NoError(t, err)
	require.Empty(t, c.AIServiceToken)
	c, err = load("api-server", env(map[string]string{"YT_PG_DSN": "x", "AI_SERVICE_TOKEN": "tok"}))
	require.NoError(t, err)
	require.Equal(t, "tok", c.AIServiceToken)
}

// CI-C-004 (1): the mock payment page is served only when YT_ENV is exactly dev or ci; unset or unknown is production.
func TestFR_AC_3_MockGatewayFailClosed(t *testing.T) {
	cases := map[string]bool{"dev": true, "ci": true, "": false, "prod": false, "production": false, "Dev": false, " dev": false, "staging": false}
	for v, on := range cases {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": v}))
		require.NoError(t, err)
		require.Equal(t, on, c.MockGateway, "YT_ENV=%q", v)
	}
	c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x"})) // variable not set at all
	require.NoError(t, err)
	require.False(t, c.MockGateway)

	// compose must not turn an unset YT_ENV into dev (review finding: that would mount the page on any compose
	// deployment without YT_ENV); .env.example, which dev and CI copy, sets dev explicitly.
	compose, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docker-compose.yml"))
	require.NoError(t, err)
	require.Contains(t, string(compose), "YT_ENV: ${YT_ENV:-prod}")
	example, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".env.example"))
	require.NoError(t, err)
	require.Regexp(t, `(?m)^YT_ENV=dev$`, string(example))
}

// TestNfrGw_MinIOPublicURL (integration finding 1, CI-B-006 (4)): the origin material links are signed for. Empty
// is a warning outside production and refused in production; a set value is an origin only; production needs https.
func TestNfrGw_MinIOPublicURL(t *testing.T) {
	check := func(ytEnv, v string) (Config, string, error) {
		m := map[string]string{"YT_PG_DSN": "x", "YT_MINIO_PUBLIC_URL": v}
		if ytEnv != "-" {
			m["YT_ENV"] = ytEnv
		}
		c, err := load("api-server", env(m))
		require.NoError(t, err, "Load never refuses on this variable (api migrate must keep working)")
		w, err := c.CheckMinIOPublicURL()
		return c, w, err
	}

	// empty: dev and ci warn and keep today's behaviour; production (prod, unknown, unset YT_ENV) refuses
	for _, e := range []string{"dev", "ci"} {
		c, w, err := check(e, "")
		require.NoError(t, err, e)
		require.Contains(t, w, "YT_MINIO_PUBLIC_URL", e)
		require.Empty(t, c.MinIOPublicURL)
		require.False(t, c.Production, e)
	}
	for _, e := range []string{"prod", "staging", "", "-"} {
		c, _, err := check(e, "")
		require.Error(t, err, "YT_ENV=%q", e)
		require.True(t, c.Production, e)
	}

	// accepted origins, stored without the trailing slash
	ok := map[string]string{
		"https://localhost": "https://localhost", "https://localhost/": "https://localhost",
		" https://localhost:8443 ": "https://localhost:8443", "https://files.example.com": "https://files.example.com",
		"https://[::1]:8443": "https://[::1]:8443",
		// as the browser sends Host (SigV4 signs it): lower case, no default port (review finding 3)
		"https://LocalHost": "https://localhost", "HTTPS://localhost": "https://localhost",
		"https://localhost:443": "https://localhost", "https://localhost:443/": "https://localhost",
		"https://localhost:80": "https://localhost:80", "https://[::1]:443": "https://[::1]",
	}
	for in, want := range ok {
		for _, e := range []string{"dev", "prod"} {
			c, w, err := check(e, in)
			require.NoError(t, err, "%s %q", e, in)
			require.Empty(t, w)
			require.Equal(t, want, c.MinIOPublicURL)
		}
	}
	// http only outside production
	_, _, err := check("dev", "http://localhost:9000")
	require.NoError(t, err)
	for in, want := range map[string]string{"http://localhost:80": "http://localhost", "http://localhost:443": "http://localhost:443"} {
		c, _, err := check("dev", in)
		require.NoError(t, err, in)
		require.Equal(t, want, c.MinIOPublicURL, in)
	}
	_, _, err = check("prod", "http://localhost:9000")
	require.ErrorContains(t, err, "https")

	for _, bad := range []string{
		"localhost", "localhost:9000", "minio:9000", "ftp://localhost", "https://", "https://:443",
		"https://localhost/yt-materials", "https://localhost/a/", "https://localhost?x=1", "https://localhost?",
		"https://localhost#f", "https://user:pw@localhost", "https://localhost:0", "https://localhost:99999",
		"https://localhost:", "https://localhost:abc", "//localhost",
	} {
		_, _, err := check("dev", bad)
		require.Error(t, err, bad)
		require.ErrorContains(t, err, "YT_MINIO_PUBLIC_URL")
	}

	// compose passes the variable to the Go services; .env.example, which dev and CI copy, sets the edge origin
	compose, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docker-compose.yml"))
	require.NoError(t, err)
	require.Contains(t, string(compose), "YT_MINIO_PUBLIC_URL: ${YT_MINIO_PUBLIC_URL:-}")
	example, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".env.example"))
	require.NoError(t, err)
	require.Regexp(t, `(?m)^YT_MINIO_PUBLIC_URL=https://localhost$`, string(example))
}

// TestFR_AC_2_CertDetailKey (CI-B-030 (2)): YT_CERT_DETAIL_KEY is base64 of 32 bytes; empty in dev or ci gives the
// development key and a warning; empty elsewhere, or a bad value anywhere, is an error that never names the value.
func TestFR_AC_2_CertDetailKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) // gitleaks:allow
	for _, e := range []string{"dev", "ci"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e}))
		require.NoError(t, err)
		k, warn, err := c.CertDetailKeyBytes()
		require.NoError(t, err, e)
		require.Equal(t, []byte(DevCertDetailKey), k, e)
		require.Len(t, k, 32)
		require.NotEmpty(t, warn, e)
		c, err = load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_CERT_DETAIL_KEY": good}))
		require.NoError(t, err)
		k, warn, err = c.CertDetailKeyBytes()
		require.NoError(t, err, e)
		require.Equal(t, []byte("0123456789abcdef0123456789abcdef"), k) // gitleaks:allow
		require.Empty(t, warn)
	}
	for _, e := range []string{"prod", "", "staging"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e}))
		require.NoError(t, err)
		_, _, err = c.CertDetailKeyBytes()
		require.Error(t, err, "empty key outside dev and ci: refuse to start (%q)", e)
		c, err = load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_CERT_DETAIL_KEY": good}))
		require.NoError(t, err)
		k, _, err := c.CertDetailKeyBytes()
		require.NoError(t, err, e)
		require.Len(t, k, 32)
	}
	short := base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key")) // gitleaks:allow
	for _, bad := range []string{short, "not base64 !!", good + "AA"} {
		for _, e := range []string{"dev", "prod"} {
			c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_CERT_DETAIL_KEY": bad}))
			require.NoError(t, err)
			_, _, err = c.CertDetailKeyBytes()
			require.Error(t, err, bad)
			require.NotContains(t, err.Error(), bad, "the error never carries the value")
		}
	}
}

func TestValidNS(t *testing.T) {
	cases := map[string]bool{
		"a1": true, "agent0123456789x": true, "a": false, "1a": false, "A1": false, "a-1": false, "agent0123456789xy": false, "": false,
	}
	for s, ok := range cases {
		require.Equal(t, ok, ValidNS(s), s)
	}
	_, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_NS": "Bad"}))
	require.Error(t, err)
}

// TestNfrSec_AdminTOTPKey (CI-A-035 (2)): YT_ADMIN_TOTP_KEY follows the rules of YT_CERT_DETAIL_KEY and is a key of
// its own: base64 of 32 bytes; empty in dev or ci gives the development key and a warning; empty elsewhere, or a bad
// value anywhere, is an error that never names the value.
func TestNfrSec_AdminTOTPKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("fedcba9876543210fedcba9876543210")) // gitleaks:allow
	for _, e := range []string{"dev", "ci"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e}))
		require.NoError(t, err)
		k, warn, err := c.AdminTOTPKeyBytes()
		require.NoError(t, err, e)
		require.Equal(t, []byte(DevAdminTOTPKey), k, e)
		require.Len(t, k, 32)
		require.NotEqual(t, DevCertDetailKey, DevAdminTOTPKey, "one key per purpose")
		require.NotEmpty(t, warn, e)
	}
	for _, e := range []string{"prod", "", "staging"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e}))
		require.NoError(t, err)
		_, _, err = c.AdminTOTPKeyBytes()
		require.Error(t, err, "empty key outside dev and ci: refuse to start (%q)", e)
		c, err = load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_ADMIN_TOTP_KEY": good}))
		require.NoError(t, err)
		k, warn, err := c.AdminTOTPKeyBytes()
		require.NoError(t, err, e)
		require.Equal(t, []byte("fedcba9876543210fedcba9876543210"), k) // gitleaks:allow
		require.Empty(t, warn)
	}
	short := base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key")) // gitleaks:allow
	for _, bad := range []string{short, "not base64 !!", good + "AA"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": "dev", "YT_ADMIN_TOTP_KEY": bad}))
		require.NoError(t, err)
		_, _, err = c.AdminTOTPKeyBytes()
		require.Error(t, err, bad)
		require.NotContains(t, err.Error(), bad)
	}
}

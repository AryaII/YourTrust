package config

import (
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

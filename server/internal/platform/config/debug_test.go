package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// CI-O-007: YT_DEBUG_ADDR is off by default and refused outside dev and ci (fail closed: an unset or unknown YT_ENV
// counts as production, as for the mock gateway).
func TestDebugAddr_OffByDefault(t *testing.T) {
	for _, e := range []string{"dev", "ci", "prod", ""} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e}))
		require.NoError(t, err, e)
		require.Empty(t, c.DebugAddr, e)
	}
}

func TestDebugAddr_RefusedInProduction(t *testing.T) {
	for _, e := range []string{"prod", "production", "DEV", ""} {
		_, err := load("worker", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_DEBUG_ADDR": "127.0.0.1:6060"}))
		require.ErrorContains(t, err, "YT_DEBUG_ADDR", "YT_ENV=%q", e)
	}
}

func TestDebugAddr_AllowedInDevAndCI(t *testing.T) {
	for _, e := range []string{"dev", "ci"} {
		c, err := load("api-server", env(map[string]string{"YT_PG_DSN": "x", "YT_ENV": e, "YT_DEBUG_ADDR": " 127.0.0.1:6060 "}))
		require.NoError(t, err, e)
		require.Equal(t, "127.0.0.1:6060", c.DebugAddr)
	}
}

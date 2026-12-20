package main

import (
	"bufio"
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
	cfg := config.Config{JWTSecret: vals["YT_JWT_SECRET"], GatewaySecret: vals["YT_GATEWAY_SECRET"]}
	require.NoError(t, checkSecrets(cfg))
}

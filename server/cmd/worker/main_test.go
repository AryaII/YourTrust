package main

import (
	"bytes"
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

// TestNfrGw_WorkerChecksMinIOPublicURL: the long-running worker applies the same YT_MINIO_PUBLIC_URL rule as the
// API server: WARN when empty outside production, refuse to start in production.
func TestNfrGw_WorkerChecksMinIOPublicURL(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	require.NoError(t, checkMinIOPublicURL(config.Config{}, log))
	require.Contains(t, buf.String(), `"level":"WARN"`)
	require.Error(t, checkMinIOPublicURL(config.Config{Production: true}, log))

	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(src), "if err := checkMinIOPublicURL(cfg, log); err != nil {")
}

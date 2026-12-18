package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJSONLineHasRequiredFields(t *testing.T) {
	var buf bytes.Buffer
	log := NewTo(&buf, "api-server", "info")
	ctx := WithUserID(WithRequestID(context.Background(), "req-1"), "01HZ8K3M5Q7R9T1V3X5Z7B9D2F")
	log.InfoContext(ctx, "hello", "route", "/healthz")
	log.DebugContext(ctx, "hidden")

	var m map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &m), buf.String())
	require.Equal(t, "info", m["level"])
	require.Equal(t, "api-server", m["service"])
	require.Equal(t, "req-1", m["request_id"])
	require.Equal(t, "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", m["user_id"])
	require.Equal(t, "hello", m["msg"])
	require.Contains(t, m["ts"], "Z")
}

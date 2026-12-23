//go:build integration

package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_BT_5_ServeMountsPrecheckInput_Integration: mountAll, the function serve uses, mounts getPrecheckInput behind
// the token check and on the real pool: no token → 401; the token and an unknown submission → 404 from the database.
func TestFR_BT_5_ServeMountsPrecheckInput_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	var logs syncBuf
	log := logging.NewTo(&logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	mountAll(e, config.Config{JWTSecret: testSecret, GatewaySecret: testSecret, AIServiceToken: internalTestToken},
		pool, rdb, n, clock.Real{}, log)

	path := "/internal/ai/precheck-input/" + ids.NewULID()
	require.Equal(t, http.StatusUnauthorized, internalGet(e, path, nil).Code)
	tok := internalTestToken
	w := internalGet(e, path, &tok)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, "NOT_FOUND", internalErrorSchema(t, w.Body.Bytes()))
	require.NotContains(t, logs.String(), internalTestToken)
}

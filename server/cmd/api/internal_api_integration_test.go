//go:build integration

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_PL_3_ServeMountsInternal_Integration: mountAll, the function serve uses, mounts the internal route behind
// the token check: no token → 401, the token and the current hash of a new claim (no evidence) → 200.
func TestFR_PL_3_ServeMountsInternal_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	var logs syncBuf
	log := logging.NewTo(&logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	mountAll(e, config.Config{JWTSecret: testSecret, GatewaySecret: testSecret, AIServiceToken: internalTestToken},
		pool, rdb, n, clock.Real{}, log)

	claimID := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	path := "/internal/ai/evidence/" + claimID + "?evidence_hash=" + "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	w := internalGet(e, path, nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	tok := internalTestToken
	w = internalGet(e, path, &tok)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"claim_id":"`+claimID+`","evidence_hash":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","items":[]}`, w.Body.String())
	require.False(t, strings.Contains(logs.String(), internalTestToken), "the token is never logged")
}

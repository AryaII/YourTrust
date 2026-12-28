//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_BT_11_ServeMountsVerifyInput_Integration: mountAll, the function serve uses, mounts getVerifyInput with the
// production adapter (verifyClaims) on the real pool. The answer carries the claim's real title, and its
// evidence_hash is the one getClaimEvidenceSnapshot accepts for the same claim (the verifier and the evidence route
// agree); an unknown id is 404.
func TestFR_BT_11_ServeMountsVerifyInput_Integration(t *testing.T) {
	h := newDirHarness(t, 4)
	rdb, n := testenv.Redis(t)
	var logs syncBuf
	log := logging.NewTo(&logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	mountAll(e, config.Config{JWTSecret: testSecret, GatewaySecret: testSecret, AIServiceToken: internalTestToken},
		h.pool, rdb, n, clock.Real{}, log)

	poster := h.fundedUser(1000)
	ev := testenv.NewEvidence(t, h.pool, poster)
	var claimID, title string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT c.id, c.title FROM evidences e JOIN claims c ON c.id = e.claim_id WHERE e.id=$1`, ev).Scan(&claimID, &title))
	w := h.publish(poster, claimID)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))

	tok := internalTestToken
	require.Equal(t, http.StatusUnauthorized, internalGet(e, "/internal/ai/verify-input/"+d.Bounty.Id, nil).Code)
	w = internalGet(e, "/internal/ai/verify-input/"+d.Bounty.Id, &tok)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var in struct {
		BountyID      string  `json:"bounty_id"`
		ClaimID       string  `json:"claim_id"`
		ClaimTitle    string  `json:"claim_title"`
		ClaimText     *string `json:"claim_text"`
		EvidenceHash  string  `json:"evidence_hash"`
		PreviousItems []any   `json:"previous_items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &in))
	assert.Equal(t, d.Bounty.Id, in.BountyID)
	assert.Equal(t, claimID, in.ClaimID)
	assert.Equal(t, title, in.ClaimTitle)
	assert.Nil(t, in.ClaimText, "claims have no body")
	assert.NotNil(t, in.PreviousItems)
	assert.Empty(t, in.PreviousItems)
	require.Len(t, in.EvidenceHash, 64)
	assert.NotEqual(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", in.EvidenceHash, "the claim has evidence")

	w = internalGet(e, "/internal/ai/evidence/"+claimID+"?evidence_hash="+in.EvidenceHash, &tok)
	require.Equal(t, http.StatusOK, w.Code, "the evidence route accepts the verifier's hash: %s", w.Body.String())

	w = internalGet(e, "/internal/ai/verify-input/"+ids.NewULID(), &tok)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, "NOT_FOUND", internalErrorSchema(t, w.Body.Bytes()))
	require.NotContains(t, logs.String(), internalTestToken)
}

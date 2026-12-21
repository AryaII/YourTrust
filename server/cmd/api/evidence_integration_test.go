//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_5_EvidenceProductionWiring_Integration: on the production wiring (wire, real JWTs, RequireActive from the
// database, claim.NoMaterials), evidence with a link is created and listed for guests; any material is refused with
// 400 on material_keys until presignUpload and the MinIO verifier ship (CI-B-006), and nothing is stored.
func TestFR_CL_5_EvidenceProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	u := testenv.NewUser(t, pool, "human")
	pair, err := tok.Issue(u, "human", 0, time.Hour)
	require.NoError(t, err)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID

	do := func(method, body, authz string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/claims/"+c+"/evidences", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodPost, `{"stance":"refute","body":"附上截图","material_keys":["materials/x"]}`, "Bearer "+pair.Access)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"field":"material_keys"`)
	require.Contains(t, w.Body.String(), "暂时不能上传材料，请填写来源链接")

	w = do(http.MethodPost, `{"stance":"refute","body":"官方辟谣","source_url":"https://example.com/notice"}`, "")
	require.Equal(t, http.StatusUnauthorized, w.Code, "guests cannot write (FR-AC-8)")

	w = do(http.MethodPost, `{"stance":"refute","body":"官方辟谣","source_url":"https://example.com/notice"}`, "Bearer "+pair.Access)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = do(http.MethodGet, "", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var p oapi.EvidencePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 1)
	require.Equal(t, "官方辟谣", p.Items[0].Body)
	require.Empty(t, p.Items[0].Materials)
	var mats int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM evidence_materials m JOIN evidences e ON e.id = m.evidence_id WHERE e.claim_id = $1`, c).Scan(&mats))
	require.Zero(t, mats)
}

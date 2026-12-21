//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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

// withEnv makes materialStore read env instead of the process environment for the rest of the test.
func withEnv(t *testing.T, env map[string]string) {
	t.Helper()
	old := getenv
	getenv = func(k string) string { return env[k] }
	t.Cleanup(func() { getenv = old })
}

// TestFR_CL_5_EvidenceProductionWiring_Integration: on the production wiring (wire, real JWTs, RequireActive from the
// database) with no object store configured (claim.NoMaterials, architecture 11.3: degrade), evidence with a link is
// created and listed for guests; any material is refused with 400 on material_keys and nothing is stored;
// presignUpload answers 503 (CI-B-007).
func TestFR_CL_5_EvidenceProductionWiring_Integration(t *testing.T) {
	withEnv(t, nil)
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

	req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/presign", strings.NewReader(`{"filename":"a.png","mime":"image/png","size_bytes":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+pair.Access)
	w = httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"SERVICE_UNAVAILABLE"`)
}

// TestFR_CL_5_MaterialsProductionWiring_Integration: with the MinIO variables set, wire builds the MinIO store in the
// namespace bucket: a file uploaded through presignUpload's link becomes evidence, and its download link works.
// Skips without YT_TEST_MINIO_ENDPOINT.
func TestFR_CL_5_MaterialsProductionWiring_Integration(t *testing.T) {
	ep := os.Getenv("YT_TEST_MINIO_ENDPOINT")
	if ep == "" {
		t.Skip("YT_TEST_MINIO_ENDPOINT not set: no MinIO")
	}
	withEnv(t, map[string]string{
		"YT_MINIO_ENDPOINT": ep, "YT_MINIO_ACCESS_KEY": os.Getenv("YT_MINIO_ACCESS_KEY"), "YT_MINIO_SECRET_KEY": os.Getenv("YT_MINIO_SECRET_KEY"),
	})
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	u := testenv.NewUser(t, pool, "human")
	pair, err := tok.Issue(u, "human", 0, time.Hour)
	require.NoError(t, err)
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	do := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", "Bearer "+pair.Access)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}

	pdf := []byte("%PDF-1.7\n% production wiring")
	w := do("/api/v1/uploads/presign", fmt.Sprintf(`{"filename":"通报.pdf","mime":"application/pdf","size_bytes":%d}`, len(pdf)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var pr oapi.PresignResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pr))
	putReq, err := http.NewRequest(http.MethodPut, pr.UploadUrl, bytes.NewReader(pdf))
	require.NoError(t, err)
	for k, v := range pr.Headers {
		putReq.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(putReq)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	w = do("/api/v1/claims/"+c+"/evidences", fmt.Sprintf(`{"stance":"support","body":"通报原文","material_keys":[%q]}`, pr.ObjectKey))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ev oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ev))
	require.Equal(t, "application/pdf", ev.Materials[0].Mime)
	get, err := http.Get(ev.Materials[0].DownloadUrl) //nolint:gosec,noctx // a link the server signed, in a test
	require.NoError(t, err)
	got, err := io.ReadAll(get.Body)
	_ = get.Body.Close()
	require.NoError(t, err)
	require.Equal(t, pdf, got)
}

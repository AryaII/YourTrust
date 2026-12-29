//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// TestFR_AC_2_CertificationProductionWiring_Integration (CI-B-030): on the production wiring, with no object store a
// certification request is 400 on material_keys (unavailable) and nothing is stored; with MinIO, a file uploaded
// through presignUpload with purpose certification becomes a pending request, the same key is refused as evidence,
// and an evidence key is refused as a certification material. The detail key is the development key (Env empty,
// not production). The MinIO half skips without YT_TEST_MINIO_ENDPOINT.
func TestFR_AC_2_CertificationProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	u := testenv.NewUser(t, pool, "human")
	pair, err := tok.Issue(u, "human", 0, time.Hour)
	require.NoError(t, err)
	var e http.Handler
	do := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", "Bearer "+pair.Access)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	count := func() int {
		var c int
		require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM certifications WHERE user_id = $1`, u).Scan(&c))
		return c
	}

	withEnv(t, nil)
	e = newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	w := do("/api/v1/certifications", fmt.Sprintf(`{"type":"real_name","material_keys":[%q]}`, "certification/"+u+"/"+ids.NewULID()))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"field":"material_keys"`)
	require.Contains(t, w.Body.String(), "unavailable")
	require.Zero(t, count())

	ep := os.Getenv("YT_TEST_MINIO_ENDPOINT")
	if ep == "" {
		t.Skip("YT_TEST_MINIO_ENDPOINT not set: no MinIO")
	}
	withEnv(t, map[string]string{
		"YT_MINIO_ENDPOINT": ep, "YT_MINIO_ACCESS_KEY": os.Getenv("YT_MINIO_ACCESS_KEY"), "YT_MINIO_SECRET_KEY": os.Getenv("YT_MINIO_SECRET_KEY"),
	})
	e = newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	upload := func(purpose string) string {
		pdf := []byte("%PDF-1.7\n% certification wiring")
		w := do("/api/v1/uploads/presign", fmt.Sprintf(`{"filename":"证件.pdf","mime":"application/pdf","size_bytes":%d%s}`, len(pdf), purpose))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var pr oapi.PresignResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pr))
		put, err := http.NewRequest(http.MethodPut, pr.UploadUrl, bytes.NewReader(pdf))
		require.NoError(t, err)
		for k, v := range pr.Headers {
			put.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(put)
		require.NoError(t, err)
		_ = res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode)
		return pr.ObjectKey
	}
	certKey := upload(`,"purpose":"certification"`)
	require.True(t, strings.HasPrefix(certKey, "certification/"+u+"/"), certKey)
	evKey := upload("")
	require.True(t, strings.HasPrefix(evKey, "evidence/"+u+"/"), evKey)

	w = do("/api/v1/certifications", fmt.Sprintf(`{"type":"real_name","material_keys":[%q]}`, evKey))
	require.Equal(t, http.StatusBadRequest, w.Code, "an evidence key is not a certification material: "+w.Body.String())
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false).ID
	w = do("/api/v1/claims/"+c+"/evidences", fmt.Sprintf(`{"stance":"support","body":"证件","material_keys":[%q]}`, certKey))
	require.Equal(t, http.StatusBadRequest, w.Code, "a certification key is not evidence: "+w.Body.String())

	w = do("/api/v1/certifications", fmt.Sprintf(`{"type":"real_name","material_keys":[%q],"detail":"王五"}`, certKey))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), certKey)
	require.Equal(t, 1, count())
}

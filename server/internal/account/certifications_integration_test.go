//go:build integration

package account

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

type certPage struct {
	Items []struct {
		ID     string  `json:"id"`
		Type   string  `json:"type"`
		Domain *string `json:"domain"`
		Status string  `json:"status"`
	} `json:"items"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
	Total    int `json:"total"`
}

func checkCertPageSchema(t *testing.T, body []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas["CertificationPage"].Value.VisitJSON(v))
}

// cert inserts a certification row of userID created ago before now.
func (h *harness) cert(userID, typ, domain, status string, ago time.Duration) string {
	id := ids.NewULID()
	var dom any
	if domain != "" {
		dom = domain
	}
	_, err := h.pool.Exec(context.Background(), `INSERT INTO certifications (id, user_id, type, domain, status, material_keys, created_at)
		VALUES ($1, $2, $3, $4, $5, ARRAY['certification/secret-object-key'], now() - $6::interval)`, id, userID, typ, dom, status, ago.String())
	require.NoError(h.t, err)
	return id
}

// TestFR_AC_2_ListMyCertifications_Integration (CI-C-016 (6)): the caller's requests in every status, newest first,
// with the domain null for real_name and media; another user's rows never appear; paging and total; the material key
// is never in the body; the body matches the contract.
func TestFR_AC_2_ListMyCertifications_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	me, tok := h.settingsUser()
	other := testenv.NewUser(t, h.pool, "human")
	oldest := h.cert(me, "real_name", "", "approved", 3*time.Hour)
	middle := h.cert(me, "domain", "health", "rejected", 2*time.Hour)
	newest := h.cert(me, "media", "", "pending", time.Hour)
	h.cert(other, "domain", "finance", "pending", time.Minute)

	w := h.do(http.MethodGet, "/api/v1/certifications", tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkCertPageSchema(t, w.Body.Bytes())
	assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	assert.NotContains(t, w.Body.String(), "secret-object-key", "materials are for moderators only")
	var p certPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, 3, p.Total)
	require.Equal(t, 1, p.Page)
	require.Equal(t, 20, p.PageSize)
	require.Len(t, p.Items, 3)
	assert.Equal(t, []string{newest, middle, oldest}, []string{p.Items[0].ID, p.Items[1].ID, p.Items[2].ID})
	assert.Equal(t, []string{"pending", "rejected", "approved"}, []string{p.Items[0].Status, p.Items[1].Status, p.Items[2].Status})
	assert.Nil(t, p.Items[0].Domain)
	require.NotNil(t, p.Items[1].Domain)
	assert.Equal(t, "health", *p.Items[1].Domain)

	w = h.do(http.MethodGet, "/api/v1/certifications?page=2&page_size=2", tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	p = certPage{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, 3, p.Total)
	require.Len(t, p.Items, 1)
	assert.Equal(t, oldest, p.Items[0].ID)

	_, fresh := h.settingsUser()
	w = h.do(http.MethodGet, "/api/v1/certifications", fresh, nil)
	require.Equal(t, http.StatusOK, w.Code)
	checkCertPageSchema(t, w.Body.Bytes())
	assert.JSONEq(t, `{"items":[],"page":1,"page_size":20,"total":0}`, w.Body.String())
}

// TestFR_AC_2_ListMyCertificationsAuthAndPaging_Integration: no token → 401; a banned user may read its own list;
// bad paging → 400 VALIDATION_FAILED.
func TestFR_AC_2_ListMyCertificationsAuthAndPaging_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	h.cert(id, "real_name", "", "pending", time.Minute)
	w := h.do(http.MethodGet, "/api/v1/certifications", "", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "LOGIN_REQUIRED")
	for _, q := range []string{"page=0", "page=x", "page_size=0", "page_size=51", "page=10000&page_size=50"} {
		w := h.do(http.MethodGet, "/api/v1/certifications?"+q, tok, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, q)
		assert.Contains(t, w.Body.String(), "VALIDATION_FAILED", q)
	}
	_, err := h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned', banned_reason = 'cert test' WHERE id = $1`, id)
	require.NoError(t, err)
	w = h.do(http.MethodGet, "/api/v1/certifications", tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"total":1`)
}

// TestFR_AC_2_ListMyCertifications_PoolOfTwo_Integration (AGENTS.md §8): 12 concurrent reads on a pool of 2 all
// answer 200 with the same total (the read holds one connection; nothing inside it takes another).
func TestFR_AC_2_ListMyCertifications_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	id, tok := h.settingsUser()
	for i, d := range []string{"health", "finance", "technology"} { // no two live rows of one (type, domain): CI-B-030 (5)
		h.cert(id, "domain", d, "pending", time.Duration(i+1)*time.Minute)
	}
	var wg sync.WaitGroup
	codes := make([]int, 12)
	bodies := make([]string, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.do(http.MethodGet, "/api/v1/certifications", tok, nil)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait() // a deadlock would hang here until the test timeout
	for i := range codes {
		require.Equal(t, http.StatusOK, codes[i], bodies[i])
		assert.Contains(t, bodies[i], `"total":3`)
	}
}

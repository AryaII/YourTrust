//go:build integration

package account

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeCertMaterials applies claim's prefix rule without an object store: each key must be certification/<userID>/…;
// down makes every call unavailable. calls (optional) counts the calls.
type fakeCertMaterials struct {
	down  bool
	calls *atomic.Int32
}

func (f fakeCertMaterials) VerifyCertification(_ context.Context, userID string, keys []string) error {
	if f.calls != nil {
		f.calls.Add(1)
	}
	if f.down {
		return fmt.Errorf("dial tcp: %w", ErrMaterialsUnavailable)
	}
	for i, k := range keys {
		if !strings.HasPrefix(k, "certification/"+userID+"/") {
			return fmt.Errorf("material %d: %w", i, ErrMaterialInvalid)
		}
	}
	return nil
}

func certMatsOr(m CertMaterials) CertMaterials {
	if m == nil {
		return fakeCertMaterials{}
	}
	return m
}

// postCert sends createCertification with the Idempotency-Key key ("" = none).
func (h *harness) postCert(tok, key string, body any) *httptest.ResponseRecorder {
	return h.postCertCtx(context.Background(), tok, key, body)
}

// postCertCtx is postCert with the request context ctx (a deadline for the CI-B-032 (a) tests).
func (h *harness) postCertCtx(ctx context.Context, tok, key string, body any) *httptest.ResponseRecorder {
	raw, err := json.Marshal(body)
	if err != nil { // t.Errorf: concurrent tests call it from their goroutines
		h.t.Errorf("marshal: %v", err)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/certifications", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	if key != "" {
		r.Header.Set(idempotency.HeaderKey, key)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, r)
	return w
}

func idemKey() string { return "cert-" + ids.NewULID() }

func checkCertSchema(t *testing.T, body []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas["Certification"].Value.VisitJSON(v))
}

type certRow struct {
	userID, typ, domain, status string
	keys                        []string
	ticket                      *string
	detail                      []byte
}

func (h *harness) certRowOf(id string) certRow {
	var r certRow
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT user_id, type, COALESCE(domain::text, ''), status,
		material_keys, ticket_id, detail_enc FROM certifications WHERE id = $1`, id).
		Scan(&r.userID, &r.typ, &r.domain, &r.status, &r.keys, &r.ticket, &r.detail))
	return r
}

func (h *harness) certCount(userID string) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT count(*) FROM certifications WHERE user_id = $1`, userID).Scan(&n))
	return n
}

type certBody struct {
	ID     string  `json:"id"`
	Type   string  `json:"type"`
	Domain *string `json:"domain"`
	Status string  `json:"status"`
}

// TestFR_AC_2_CreateCertification_Integration (CI-B-030): each type creates a pending row with its keys; the detail is
// stored sealed and opens with the key; no detail is NULL; ticket_id stays NULL; no outbox row; the
// answer matches the contract and carries neither keys nor detail; the new request is in listMyCertifications.
func TestFR_AC_2_CreateCertification_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	me, tok := h.settingsUser()
	sealer, err := NewDetailSealer(testCertKey)
	require.NoError(t, err)

	cases := []struct {
		body   map[string]any
		domain string
		detail string
	}{
		{map[string]any{"type": "real_name", "material_keys": []string{certKey(me), certKey(me)}, "detail": "张三，身份证尾号 1234"}, "", "张三，身份证尾号 1234"},
		{map[string]any{"type": "domain", "domain": "health", "material_keys": []string{certKey(me)}}, "health", ""},
		{map[string]any{"type": "media", "material_keys": []string{certKey(me)}, "detail": "某某日报 记者"}, "", "某某日报 记者"},
	}
	var created []string
	for _, tc := range cases {
		w := h.postCert(tok, idemKey(), tc.body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		checkCertSchema(t, w.Body.Bytes())
		assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		assert.NotContains(t, w.Body.String(), "certification/", "keys are never returned")
		assert.NotContains(t, w.Body.String(), "detail")
		var b certBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
		require.True(t, ids.ValidULID(b.ID))
		assert.Equal(t, "pending", b.Status)
		assert.Equal(t, tc.body["type"], b.Type)
		if tc.domain == "" {
			assert.Nil(t, b.Domain)
		} else {
			require.NotNil(t, b.Domain)
			assert.Equal(t, tc.domain, *b.Domain)
		}
		r := h.certRowOf(b.ID)
		assert.Equal(t, me, r.userID)
		assert.Equal(t, "pending", r.status)
		assert.Equal(t, tc.domain, r.domain)
		assert.Equal(t, tc.body["material_keys"], r.keys)
		assert.Nil(t, r.ticket, "no ticket until the back office exists (CI-B-030 (3))")
		if tc.detail == "" {
			assert.Nil(t, r.detail, "no detail: NULL")
		} else {
			assert.False(t, bytes.Contains(r.detail, []byte(tc.detail)), "sealed at rest")
			plain, err := sealer.Open(b.ID, r.detail)
			require.NoError(t, err)
			assert.Equal(t, tc.detail, string(plain))
		}
		var outbox int
		require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox_events WHERE aggregate_id = $1`, b.ID).Scan(&outbox))
		assert.Zero(t, outbox, "no domain event")
		created = append(created, b.ID)
	}
	w := h.do(http.MethodGet, "/api/v1/certifications", tok, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var p certPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, 3, p.Total)
	assert.ElementsMatch(t, created, []string{p.Items[0].ID, p.Items[1].ID, p.Items[2].ID})
}

// TestFR_AC_2_CertificationExists_Integration (CI-B-030 (4)): a pending or an approved request of the same type and
// domain is 409 CERTIFICATION_EXISTS and writes nothing; a rejected one does not block; another domain, another
// type or another user's request does not block.
func TestFR_AC_2_CertificationExists_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	me, tok := h.settingsUser()
	other := testenv.NewUser(t, h.pool, "human")
	h.cert(me, "domain", "health", "pending", time.Hour)
	h.cert(me, "real_name", "", "approved", time.Hour)
	h.cert(me, "media", "", "rejected", time.Hour)
	h.cert(other, "domain", "finance", "pending", time.Hour)

	for _, body := range []map[string]any{
		{"type": "domain", "domain": "health", "material_keys": []string{certKey(me)}},
		{"type": "real_name", "material_keys": []string{certKey(me)}},
	} {
		before := h.certCount(me)
		w := h.postCert(tok, idemKey(), body)
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `"code":"CERTIFICATION_EXISTS"`)
		assert.Contains(t, w.Body.String(), "你已有相同的认证申请或认证")
		assert.Equal(t, before, h.certCount(me), "nothing written")
	}
	for _, body := range []map[string]any{
		{"type": "media", "material_keys": []string{certKey(me)}},                        // only a rejected one exists
		{"type": "domain", "domain": "finance", "material_keys": []string{certKey(me)}},  // another domain; another user's
		{"type": "domain", "domain": "politics", "material_keys": []string{certKey(me)}}, // another domain
	} {
		w := h.postCert(tok, idemKey(), body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	w := h.postCert(tok, idemKey(), map[string]any{"type": "media", "material_keys": []string{certKey(me)}})
	require.Equal(t, http.StatusConflict, w.Code, "the new media request is pending now")
}

// TestFR_AC_2_CreateCertificationRefusals_Integration: guest 401; banned 403 ACCOUNT_BANNED; no Idempotency-Key 400;
// the domain rule 400 VALIDATION_FAILED; an evidence key, another user's key or a store that is down 400 on
// material_keys; nothing is written by any of them; 422 is never used for a rule.
func TestFR_AC_2_CreateCertificationRefusals_Integration(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, opts{})
	me, tok := h.settingsUser()
	ok := map[string]any{"type": "real_name", "material_keys": []string{certKey(me)}}

	w := h.postCert("", idemKey(), ok)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	w = h.postCert(tok, "", ok)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	for name, body := range map[string]map[string]any{
		"domain missing":      {"type": "domain", "material_keys": []string{certKey(me)}},
		"domain on real_name": {"type": "real_name", "domain": "health", "material_keys": []string{certKey(me)}},
		"evidence key":        {"type": "real_name", "material_keys": []string{"evidence/" + me + "/" + ids.NewULID()}},
		"another user's key":  {"type": "real_name", "material_keys": []string{certKey(ids.NewULID())}},
		"no keys":             {"type": "real_name", "material_keys": []string{}},
	} {
		w := h.postCert(tok, idemKey(), body)
		require.Equal(t, http.StatusBadRequest, w.Code, name+": "+w.Body.String())
		assert.Contains(t, w.Body.String(), "VALIDATION_FAILED", name)
	}
	w = h.postCert(tok, idemKey(), map[string]any{"type": "real_name", "material_keys": []string{"evidence/" + me + "/" + ids.NewULID()}})
	assert.Contains(t, w.Body.String(), `"field":"material_keys"`)
	assert.Contains(t, w.Body.String(), "material_key")
	require.Zero(t, h.certCount(me))

	down := newHarness(t, opts{certMats: fakeCertMaterials{down: true, calls: &calls}})
	dme, dtok := down.settingsUser()
	w = down.postCert(dtok, idemKey(), map[string]any{"type": "media", "material_keys": []string{certKey(dme)}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "unavailable")
	assert.Equal(t, int32(1), calls.Load())
	require.Zero(t, down.certCount(dme))

	_, err := h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned', banned_reason = 'cert test' WHERE id = $1`, me)
	require.NoError(t, err)
	w = h.postCert(tok, idemKey(), ok)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "ACCOUNT_BANNED")
	require.Zero(t, h.certCount(me))
}

// TestFR_AC_2_CreateCertificationIdempotent_Integration (conventions §6): the same key and body give the same 201
// and one row, without asking the object store again; the same key with another body is refused; after a 409 the
// key is free again (errors are not stored).
func TestFR_AC_2_CreateCertificationIdempotent_Integration(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, opts{certMats: fakeCertMaterials{calls: &calls}})
	me, tok := h.settingsUser()
	key := idemKey()
	body := map[string]any{"type": "domain", "domain": "finance", "material_keys": []string{certKey(me)}, "detail": "某银行 分析师"}
	first := h.postCert(tok, key, body)
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	again := h.postCert(tok, key, body)
	require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
	assert.JSONEq(t, first.Body.String(), again.Body.String(), "the same row")
	assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
	assert.Equal(t, int32(1), calls.Load(), "a replay does not ask the object store")
	require.Equal(t, 1, h.certCount(me))

	other := map[string]any{"type": "media", "material_keys": []string{certKey(me)}}
	w := h.postCert(tok, key, other)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, "a reused key with another body (conventions §6): "+w.Body.String())
	require.Equal(t, 1, h.certCount(me))

	k2 := idemKey()
	w = h.postCert(tok, k2, body)
	require.Equal(t, http.StatusConflict, w.Code, "a new key: the same request is pending")
	h.cert(me, "media", "", "rejected", time.Minute)
	_, err := h.pool.Exec(context.Background(), `UPDATE certifications SET status = 'rejected' WHERE user_id = $1 AND domain = 'finance'`, me)
	require.NoError(t, err)
	w = h.postCert(tok, k2, body)
	require.Equal(t, http.StatusCreated, w.Code, "the 409 was not stored: the key works once the old request is rejected")
}

// TestFR_AC_2_CreateCertificationConcurrent_Integration (CI-B-030 (5)): two identical requests at once (two keys)
// give one 201 and one 409 and one row; repeated, so the race is really run.
func TestFR_AC_2_CreateCertificationConcurrent_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	for round := 0; round < 10; round++ {
		me, tok := h.settingsUser()
		body := map[string]any{"type": "domain", "domain": "technology", "material_keys": []string{certKey(me)}}
		var wg sync.WaitGroup
		codes := make([]int, 2)
		start := make(chan struct{})
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				codes[i] = h.postCert(tok, idemKey(), body).Code
			}(i)
		}
		close(start)
		wg.Wait()
		assert.ElementsMatch(t, []int{http.StatusCreated, http.StatusConflict}, codes, "round %d", round)
		require.Equal(t, 1, h.certCount(me), "round %d", round)
	}
}

// TestFR_AC_2_CreateCertification_PoolOfTwo_Integration (AGENTS.md §8): 12 concurrent requests of one user on a pool
// of 2 connections finish (the per-user lock waits on the holder's own connection; nothing takes a second one):
// exactly one 201, eleven 409, one row.
func TestFR_AC_2_CreateCertification_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	me, tok := h.settingsUser()
	body := map[string]any{"type": "media", "material_keys": []string{certKey(me)}}
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.postCert(tok, idemKey(), body).Code
		}(i)
	}
	wg.Wait() // a deadlock would hang here until the test timeout
	created := 0
	for _, c := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusConflict}, c)
		if c == http.StatusCreated {
			created++
		}
	}
	require.Equal(t, 1, created)
	require.Equal(t, 1, h.certCount(me))
}

// TestFR_AC_2_CertificationDetailNotLogged_Integration (CI-B-030 (2), AGENTS.md §8): the log of one request, at
// debug level, holds neither the detail nor the key (raw or base64), nor a material key.
func TestFR_AC_2_CertificationDetailNotLogged_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	me, tok := h.settingsUser()
	detail := "李四 身份证 110101198001010011" // gitleaks:allow
	mk := certKey(me)
	before := len(h.logs.String())
	w := h.postCert(tok, idemKey(), map[string]any{"type": "real_name", "material_keys": []string{mk}, "detail": detail})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	logs := h.logs.String()[before:]
	require.NotEmpty(t, logs, "the request was logged")
	for _, secret := range []string{detail, "李四", "110101198001010011", string(testCertKey), base64.StdEncoding.EncodeToString(testCertKey), mk} {
		assert.NotContains(t, logs, secret)
	}
}

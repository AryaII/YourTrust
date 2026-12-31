//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

type fakeObject struct {
	owner, mime string
	size        int64
}

// fakeMaterials stands in for the object store: an object is usable by its uploader only. down = the store fails.
type fakeMaterials struct {
	mu      sync.Mutex
	objects map[string]fakeObject
	down    bool
	calls   atomic.Int32 // Verify calls
	signed  atomic.Int32 // DownloadURL calls: each link differs, so a re-signed link can be told from a stored one
	// hang, when set, makes Verify wait until it is closed or the request's context ends: an object store that does
	// not answer. Each waiting call first sends on entered (CI-B-032 (a) tests).
	hang    chan struct{}
	entered chan struct{}
	// verified, when set, gets one value each time Verify returns (buffered by the test).
	verified chan struct{}
}

// setHang makes every later Verify wait until release is closed; entered gets one value per call that starts waiting
// (buffer n).
func (f *fakeMaterials) setHang(n int) (release, entered chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hang, f.entered = make(chan struct{}), make(chan struct{}, n)
	return f.hang, f.entered
}

func (f *fakeMaterials) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeMaterials) put(owner, mime string, size int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := "materials/" + owner + "/" + ids.NewULID()
	f.objects[key] = fakeObject{owner: owner, mime: mime, size: size}
	return key
}

func (f *fakeMaterials) Verify(ctx context.Context, userID string, keys []string) ([]Material, error) {
	f.calls.Add(1)
	f.mu.Lock()
	hang, entered, verified := f.hang, f.entered, f.verified
	f.mu.Unlock()
	if verified != nil {
		defer func() { verified <- struct{}{} }()
	}
	if hang != nil { // wait outside the lock, as a slow network call would
		entered <- struct{}{}
		select {
		case <-hang:
		case <-ctx.Done():
			return nil, fmt.Errorf("object store: %w", ErrMaterialsUnavailable)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, fmt.Errorf("object store: %w", ErrMaterialsUnavailable)
	}
	out := make([]Material, 0, len(keys))
	for _, k := range keys {
		o, ok := f.objects[k]
		if !ok || o.owner != userID {
			return nil, fmt.Errorf("key %d: %w", len(out), ErrMaterialInvalid)
		}
		out = append(out, Material{Key: k, Mime: o.mime, Size: o.size})
	}
	return out, nil
}

func (f *fakeMaterials) DownloadURL(_ context.Context, key string) (string, error) {
	return fmt.Sprintf("https://files.example.test/%s?sig=%d", key, f.signed.Add(1)), nil
}

// evidence posts createEvidence; key "" = a fresh key, "-" = no header.
func (h *harness) evidence(token, claimID, key string, body any) *httptest.ResponseRecorder {
	return h.evidenceCtx(context.Background(), token, claimID, key, body)
}

// evidenceCtx is evidence with the request context ctx (a deadline for the CI-B-032 (a) tests).
func (h *harness) evidenceCtx(ctx context.Context, token, claimID, key string, body any) *httptest.ResponseRecorder {
	raw, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		if err != nil { // not require: concurrent tests call this from their goroutines
			h.t.Errorf("marshal: %v", err)
		}
		raw = string(b)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/claims/"+claimID+"/evidences", bytes.NewReader([]byte(raw)))
	req.Header.Set("Content-Type", "application/json")
	switch key {
	case "":
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	case "-":
	default:
		req.Header.Set("Idempotency-Key", key)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *harness) evidences(token, claimID, query string) (*httptest.ResponseRecorder, oapi.EvidencePage) {
	w := h.get(token, "/api/v1/claims/"+claimID+"/evidences"+query)
	var p oapi.EvidencePage
	if w.Code == http.StatusOK {
		schemaCheck(h.t, "EvidencePage", w.Body.Bytes())
		require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	}
	return w, p
}

func linkEvidence(body string) map[string]any {
	return map[string]any{"stance": "refute", "body": body, "source_url": "https://example.com/report/" + ids.NewULID()}
}

// ruleOf returns field → rule of a 400 VALIDATION_FAILED.
func ruleOf(t *testing.T, w *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	schemaCheck(t, "Error", w.Body.Bytes())
	var e struct {
		Code    string
		Details struct {
			Fields []struct{ Field, Rule string }
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e))
	require.Equal(t, "VALIDATION_FAILED", e.Code)
	out := map[string]string{}
	for _, f := range e.Details.Fields {
		out[f.Field] = f.Rule
	}
	return out
}

func (h *harness) nothingStored(t *testing.T, claimID, user string) {
	t.Helper()
	require.Equal(t, 0, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, claimID))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, user))
	require.Empty(t, h.outbox(claimID))
}

// TestFR_CL_5_CreateEvidenceWithLink_Integration: evidence with a source link is stored with its evidence.submitted
// outbox row (no body or link in the payload), shows in listEvidences and in getClaim's evidence_count, and does not
// show in the comment list (evidence and comments stay separate, FR-CL-5).
func TestFR_CL_5_CreateEvidenceWithLink_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	body := map[string]any{"stance": "support", "body": "  官方通报原文\r\n第二段  ", "source_url": "https://example.gov.cn/notice/1?a=1"}

	w := h.evidence(u, c, "", body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "Evidence", w.Body.Bytes())
	var ev oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ev))
	require.Equal(t, c, ev.ClaimId)
	require.Equal(t, u, ev.Author.Id)
	require.NotEmpty(t, ev.Author.Nickname)
	require.Equal(t, oapi.EvidenceStanceSupport, ev.Stance)
	require.Equal(t, "官方通报原文\n第二段", ev.Body, "trimmed, CRLF stored as LF")
	require.Equal(t, "https://example.gov.cn/notice/1?a=1", *ev.SourceUrl)
	require.Equal(t, []oapi.MaterialRef{}, ev.Materials)
	require.Equal(t, oapi.EvidenceStatusActive, ev.Status)
	require.Zero(t, ev.TipsTotal)
	require.Equal(t, h.clk.Now(), ev.CreatedAt)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE id = $1 AND has_material = false`, ev.Id))

	out := h.outbox(c)
	require.Len(t, out, 1)
	require.Equal(t, "evidence.submitted", out[0].Type)
	require.Equal(t, map[string]any{"evidence_id": ev.Id, "claim_id": c, "author_id": u, "stance": "support", "source_type": "link"}, out[0].Payload)

	_, p := h.evidences("", c, "") // guests may read (FR-AC-8)
	require.Len(t, p.Items, 1)
	require.Equal(t, ev, p.Items[0])
	require.Equal(t, 1, *p.Total)
	require.Equal(t, 1, h.detail("", c).Claim.EvidenceCount)
	require.Equal(t, 0, h.detail("", c).Claim.CommentCount)
	cw := h.get("", "/api/v1/claims/"+c+"/comments")
	require.Equal(t, http.StatusOK, cw.Code)
	require.Contains(t, cw.Body.String(), `"items":[]`, "evidence is not a comment")
}

// TestFR_CL_5_CreateEvidenceWithMaterials_Integration: verified materials are stored with the type and size the
// object store reports (not what a client could claim) and come back with download links; a link plus materials is
// source_type both.
func TestFR_CL_5_CreateEvidenceWithMaterials_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	k1, k2 := h.mats.put(u, "image/png", 2048), h.mats.put(u, "application/pdf", MaxMaterialBytes)

	w := h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "截图和原文 PDF", "material_keys": []string{k1, k2}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "Evidence", w.Body.Bytes())
	var ev oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ev))
	require.Nil(t, ev.SourceUrl)
	require.Len(t, ev.Materials, 2)
	require.Equal(t, "image/png", ev.Materials[0].Mime)
	require.Equal(t, 2048, ev.Materials[0].SizeBytes)
	require.Equal(t, "application/pdf", ev.Materials[1].Mime)
	require.Equal(t, MaxMaterialBytes, ev.Materials[1].SizeBytes)
	require.Contains(t, ev.Materials[0].DownloadUrl, k1)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE id = $1 AND has_material AND source_url IS NULL`, ev.Id))
	require.Equal(t, 2, h.count(`SELECT count(*) FROM evidence_materials WHERE evidence_id = $1`, ev.Id))
	require.Equal(t, "material", h.outbox(c)[0].Payload["source_type"])

	k3 := h.mats.put(u, "image/webp", 10)
	w = h.evidence(u, c, "", map[string]any{"stance": "support", "body": "链接加图", "source_url": "http://example.com/x", "material_keys": []string{k3}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	types := []string{}
	for _, o := range h.outbox(c) {
		types = append(types, o.Payload["source_type"].(string))
	}
	require.ElementsMatch(t, []string{"material", "both"}, types)

	_, p := h.evidences(u, c, "")
	require.Len(t, p.Items, 2)
	require.Equal(t, "链接加图", p.Items[0].Body, "newest first")
	require.Len(t, p.Items[0].Materials, 1)
	require.Len(t, p.Items[1].Materials, 2)
	for i, m := range p.Items[1].Materials {
		want := ev.Materials[i]
		require.Equal(t, []any{want.Id, want.Mime, want.SizeBytes}, []any{m.Id, m.Mime, m.SizeBytes}, "listed as created")
		require.NotEqual(t, want.DownloadUrl, m.DownloadUrl, "each read signs a fresh link")
	}
}

// TestFR_CL_5_MaterialsRefused_Integration: a key the caller did not upload, or any key while the object store is
// unavailable (the production NoMaterials until presignUpload ships), is 400 on material_keys and stores nothing.
func TestFR_CL_5_MaterialsRefused_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u, other := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	foreign := h.mats.put(other, "image/png", 10)

	w := h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "别人的材料", "material_keys": []string{foreign}})
	require.Equal(t, map[string]string{"material_keys": "material_key"}, ruleOf(t, w))
	w = h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "不存在的材料", "material_keys": []string{"materials/nope"}})
	require.Equal(t, map[string]string{"material_keys": "material_key"}, ruleOf(t, w))

	mine := h.mats.put(u, "image/png", 10)
	h.mats.setDown(true)
	w = h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "存储不可用", "material_keys": []string{mine}, "source_url": "https://example.com/a"})
	require.Equal(t, map[string]string{"material_keys": "unavailable"}, ruleOf(t, w), "a link does not make an unchecked material acceptable")
	require.Equal(t, "暂时不能上传材料，请填写来源链接", errorOf(t, w).Message)
	h.nothingStored(t, c, u)
}

// TestFR_CL_5_E31_InvalidSourceRefused_Integration (E31): a link that is not http or https, or no link and no
// material, is refused next to the field and nothing is created (no row, no event, no idempotency key). The object
// store is not asked when the body is already invalid.
func TestFR_CL_5_E31_InvalidSourceRefused_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	valid := []string{h.mats.put(u, "image/png", 10)} // a usable material must not rescue, or even reach, a bad body
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"ftp with a valid material", map[string]any{"stance": "support", "body": "x", "source_url": "ftp://example.com/a", "material_keys": valid}, map[string]string{"source_url": "url"}},
		{"bad stance with a valid material", map[string]any{"stance": "both", "body": "x", "material_keys": valid}, map[string]string{"stance": "enum"}},
		{"ftp", map[string]any{"stance": "support", "body": "x", "source_url": "ftp://example.com/a"}, map[string]string{"source_url": "url"}},
		{"javascript", map[string]any{"stance": "support", "body": "x", "source_url": "javascript:alert(1)"}, map[string]string{"source_url": "url"}},
		{"upper-case scheme", map[string]any{"stance": "support", "body": "x", "source_url": "HTTPS://example.com"}, map[string]string{"source_url": "url"}},
		{"no host", map[string]any{"stance": "support", "body": "x", "source_url": "https://"}, map[string]string{"source_url": "url"}},
		{"too long", map[string]any{"stance": "support", "body": "x", "source_url": "https://e.com/" + strings.Repeat("a", SourceURLMax)}, map[string]string{"source_url": "url"}},
		{"neither", map[string]any{"stance": "support", "body": "x"}, map[string]string{"source_url": "source_required"}},
		{"null link", map[string]any{"stance": "support", "body": "x", "source_url": nil}, map[string]string{"source_url": "source_required"}},
		{"several fields", map[string]any{"stance": "maybe", "body": "", "source_url": "ftp://x"}, map[string]string{"stance": "enum", "body": "length", "source_url": "url"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ruleOf(t, h.evidence(u, c, "", tc.body)))
		})
	}
	require.Zero(t, h.mats.calls.Load())
	h.nothingStored(t, c, u)
}

// TestFR_CL_5_E52_NoSourceNoMaterial_Integration (E52, the claim-evidence rule): an empty material list counts as no
// material, more than 5 materials or a repeated or malformed key is refused, and nothing is stored.
func TestFR_CL_5_E52_NoSourceNoMaterial_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	six := make([]string, 6)
	for i := range six {
		six[i] = h.mats.put(u, "image/png", 1)
	}
	for _, tc := range []struct {
		name string
		keys any
		want string
	}{
		{"empty list", []string{}, "source_required"},
		{"six", six, "material_key"},
		{"repeated", []string{six[0], six[0]}, "material_key"},
		{"dot dot", []string{"materials/../x"}, "material_key"},
		{"space", []string{"a b"}, "material_key"},
		{"not a list", "materials/x", "material_key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ruleOf(t, h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "x", "material_keys": tc.keys}))
			if tc.want == "source_required" {
				require.Equal(t, map[string]string{"source_url": tc.want}, f)
			} else {
				require.Equal(t, map[string]string{"material_keys": tc.want}, f)
			}
		})
	}
	h.nothingStored(t, c, u)
	w := h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "五个材料是上限", "material_keys": six[:5]})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// TestFR_CL_5_E32_LinkNotFetched_Integration (E32): the link is checked for shape only. A link to a server that
// counts its requests is accepted and the server is never called; a link to a host that cannot resolve is accepted
// too (whether it still opens is the reviewers' call).
func TestFR_CL_5_E32_LinkNotFetched_Integration(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	for _, link := range []string{srv.URL + "/gone", "https://dead-link.invalid/page"} {
		start := time.Now()
		w := h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "原链接已失效", "source_url": link})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.Less(t, time.Since(start), 2*time.Second)
	}
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, hits.Load(), "the server never fetches the link")
}

// TestFR_CL_5_E34_EvidenceOnFoldedClaim_Integration (E34, the evidence row of the folded-claim table): the author of
// a folded claim gets 409 CLAIM_FOLDED, anyone else 404 as for a missing claim; nothing is stored. A folded claim's
// evidence list is shown to its author only.
func TestFR_CL_5_E34_EvidenceOnFoldedClaim_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	author, other := h.user(), h.user()
	f := testenv.NewClaim(t, h.pool, author, true).ID
	for _, tc := range []struct {
		user, code, msg string
		status          int
	}{
		{author, "CLAIM_FOLDED", "该说法已折叠", http.StatusConflict},
		{other, "NOT_FOUND", "说法不存在或已被删除", http.StatusNotFound},
	} {
		w := h.evidence(tc.user, f, "", linkEvidence("折叠后不能提交证据"))
		require.Equal(t, tc.status, w.Code, w.Body.String())
		require.Equal(t, apiErr{Code: tc.code, Message: tc.msg}, errorOf(t, w))
		h.nothingStored(t, f, tc.user)
	}
	w := h.evidence(other, ids.NewULID(), "", linkEvidence("不存在的说法"))
	require.Equal(t, http.StatusNotFound, w.Code)
	w = h.evidence(other, "not-a-ulid", "", linkEvidence("坏编号"))
	require.Equal(t, http.StatusNotFound, w.Code)

	w, p := h.evidences(author, f, "")
	require.Equal(t, http.StatusOK, w.Code, "the author sees the folded claim's list")
	require.Empty(t, p.Items)
	for _, tok := range []string{other, ""} {
		w, _ = h.evidences(tok, f, "")
		require.Equal(t, http.StatusNotFound, w.Code, "others and guests: as missing")
	}
}

// TestFR_CL_5_E34_FoldDuringEvidence_Integration: the claim row is read FOR SHARE, so a fold that holds the row makes
// the evidence wait; once the fold commits the author gets 409 and no evidence lands on the folded claim.
func TestFR_CL_5_E34_FoldDuringEvidence_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, u, false).ID
	ctx := context.Background()
	fold, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = fold.Rollback(ctx) }()
	_, err = fold.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, c)
	require.NoError(t, err)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.evidence(u, c, "", linkEvidence("和折叠同时到达的证据")) }()
	select {
	case w := <-done:
		t.Fatalf("the evidence did not wait for the fold: %d %s", w.Code, w.Body.String())
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, fold.Commit(ctx))
	w := <-done
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, 0, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
}

// TestFR_CL_5_CreateEvidenceIdempotent_Integration: no key is 400; 12 racing requests with one key store one
// evidence (each answer is the stored 201 or 409 REQUEST_IN_PROGRESS); a replay returns the same body with
// Idempotent-Replayed; the same key with another body is 422 IDEMPOTENCY_KEY_REUSED.
func TestFR_CL_5_CreateEvidenceIdempotent_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	body := linkEvidence("重复提交的证据")

	w := h.evidence(u, c, "-", body)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", errorOf(t, w).Code)

	key := "k-" + ids.NewULID()
	var wg sync.WaitGroup
	codes := make([]int, 12)
	bodies := make([]string, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := h.evidence(u, c, key, body)
			codes[i], bodies[i] = r.Code, r.Body.String()
		}(i)
	}
	wg.Wait()
	var first string
	for i, code := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusConflict}, code, bodies[i])
		if code == http.StatusCreated {
			if first == "" {
				first = bodies[i]
			}
			require.JSONEq(t, first, bodies[i])
		} else {
			require.Contains(t, bodies[i], "REQUEST_IN_PROGRESS")
		}
	}
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
	require.Len(t, h.outbox(c), 1)

	w = h.evidence(u, c, key, body)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	if first != "" {
		require.JSONEq(t, first, w.Body.String())
	}
	other := linkEvidence("换了内容")
	w = h.evidence(u, c, key, other)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errorOf(t, w).Code)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
}

// TestFR_CL_5_ReplayWithoutObjectStore_Integration (review finding): a committed evidence with materials whose answer
// was lost is replayed as the stored 201 even when the object store is down by then; the object store is not asked
// for a replay, a reused key with another body (422), or a missing key (400); the replay re-signs its download links.
func TestFR_CL_5_ReplayWithoutObjectStore_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	body := map[string]any{"stance": "refute", "body": "截图", "material_keys": []string{h.mats.put(u, "image/jpeg", 300)}}
	key := "k-" + ids.NewULID()

	w := h.evidence(u, c, key, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var first oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))
	require.Equal(t, int32(1), h.mats.calls.Load())

	h.mats.setDown(true)
	w = h.evidence(u, c, key, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	schemaCheck(t, "Evidence", w.Body.Bytes())
	var replay oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replay))
	require.Equal(t, first.Id, replay.Id)
	require.Len(t, replay.Materials, 1)
	require.Equal(t, first.Materials[0].Id, replay.Materials[0].Id)
	require.NotEqual(t, first.Materials[0].DownloadUrl, replay.Materials[0].DownloadUrl, "a replay signs a fresh link")

	other := map[string]any{"stance": "refute", "body": "换了材料", "material_keys": []string{"materials/other"}}
	w = h.evidence(u, c, key, other)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	w = h.evidence(u, c, "-", body)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", errorOf(t, w).Code)
	require.Equal(t, int32(1), h.mats.calls.Load(), "only the first request asked the object store")
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
}

// TestFR_CL_5_ListEvidences_Integration: newest first with stable paging, folded evidence hidden, total and has_more,
// bad paging 400, unknown or malformed claim 404.
func TestFR_CL_5_ListEvidences_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	var created []string
	for i := 0; i < 5; i++ {
		w := h.evidence(u, c, "", linkEvidence(fmt.Sprintf("证据 %d", i)))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var ev oapi.Evidence
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ev))
		created = append(created, ev.Id)
		h.clk.Advance(time.Second)
	}
	_, err := h.pool.Exec(context.Background(), `UPDATE evidences SET status = 'folded' WHERE id = $1`, created[4])
	require.NoError(t, err)

	_, p1 := h.evidences("", c, "?page=1&page_size=2")
	_, p2 := h.evidences("", c, "?page=2&page_size=2")
	require.Equal(t, 4, *p1.Total, "folded evidence is not counted")
	require.True(t, p1.HasMore)
	require.False(t, p2.HasMore)
	got := []string{}
	for _, it := range append(p1.Items, p2.Items...) {
		got = append(got, it.Id)
	}
	require.Equal(t, []string{created[3], created[2], created[1], created[0]}, got)
	require.Equal(t, 4, h.detail("", c).Claim.EvidenceCount)

	for _, q := range []string{"?page=0", "?page_size=51", "?page=x"} {
		w, _ := h.evidences("", c, q)
		require.Equal(t, http.StatusBadRequest, w.Code, q)
	}
	for _, id := range []string{ids.NewULID(), "bad"} {
		w, _ := h.evidences("", id, "")
		require.Equal(t, http.StatusNotFound, w.Code)
	}
}

// TestFR_CL_5_EvidencePoolOfTwo_Integration (AGENTS.md §8, from the FR-BT-1 review): with a pool of 2 connections, 12
// concurrent createEvidence and 12 listEvidences finish (no second connection is taken inside a transaction).
func TestFR_CL_5_EvidencePoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	keys := make([]string, 12) // one object per evidence item: an object backs at most one (CI-B-006 (5))
	for i := range keys {
		keys[i] = h.mats.put(u, "image/jpeg", 100)
	}
	var wg sync.WaitGroup
	codes := make(chan int, 24)
	for i := 0; i < 12; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			b := linkEvidence(fmt.Sprintf("并发证据 %d", i))
			if i%2 == 0 {
				b["material_keys"] = []string{keys[i]}
			}
			codes <- h.evidence(u, c, "", b).Code
		}(i)
		go func() {
			defer wg.Done()
			w, _ := h.evidences("", c, "")
			codes <- w.Code
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("requests did not finish within 30 s on a 2-connection pool")
	}
	close(codes)
	created := 0
	for code := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusOK}, code)
		if code == http.StatusCreated {
			created++
		}
	}
	require.Equal(t, 12, created)
	require.Equal(t, 12, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
}

// TestFR_CL_5_MaterialUsedOnce_Integration (CI-B-006 (5), migration 0003): an uploaded object backs at most one
// evidence item. A second use, on the same or another claim, is 400 material_used on material_keys (not 500) and
// stores nothing; 10 racing requests (separate idempotency keys) for one object leave exactly one evidence item.
func TestFR_CL_5_MaterialUsedOnce_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c1 := testenv.NewClaim(t, h.pool, h.user(), false).ID
	c2 := testenv.NewClaim(t, h.pool, h.user(), false).ID
	key := h.mats.put(u, "image/png", 10)
	body := map[string]any{"stance": "refute", "body": "同一张截图", "material_keys": []string{key}}
	require.Equal(t, http.StatusCreated, h.evidence(u, c1, "", body).Code)
	for _, c := range []string{c1, c2} {
		w := h.evidence(u, c, "", body)
		require.Equal(t, map[string]string{"material_keys": "material_used"}, ruleOf(t, w))
		require.Equal(t, "该材料已用于其他证据，请重新上传", errorOf(t, w).Message)
	}
	require.Equal(t, 0, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c2))
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidence_materials WHERE object_key = $1`, key))

	race := h.mats.put(u, "image/png", 10)
	codes := make([]int, 10)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.evidence(u, c2, "", map[string]any{"stance": "support", "body": fmt.Sprintf("抢同一个材料 %d", i), "material_keys": []string{race}}).Code
		}(i)
	}
	wg.Wait()
	won := 0
	for _, code := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusBadRequest}, code)
		if code == http.StatusCreated {
			won++
		}
	}
	require.Equal(t, 1, won, "exactly one request gets the object")
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidence_materials WHERE object_key = $1`, race))
	require.Equal(t, 1, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c2))
	require.Len(t, h.outbox(c2), 1, "the losers wrote no event")
}

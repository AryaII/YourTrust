//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// realStore is the MinIO store of the test namespace (bucket <ns>-yt-materials, created by make ns-create). It skips
// when YT_TEST_MINIO_ENDPOINT is not set (CI has no MinIO). Browser links use the same endpoint.
func realStore(t *testing.T) *MinIOMaterials {
	t.Helper()
	ep := os.Getenv("YT_TEST_MINIO_ENDPOINT")
	if ep == "" {
		t.Skip("YT_TEST_MINIO_ENDPOINT not set: no MinIO")
	}
	m, err := NewMinIOMaterials(MinIOConfig{
		Endpoint: ep, PublicURL: ep, AccessKey: os.Getenv("YT_MINIO_ACCESS_KEY"), SecretKey: os.Getenv("YT_MINIO_SECRET_KEY"),
		Region: DefaultRegion, Bucket: ns.NS(os.Getenv("YT_NS")).Bucket(MaterialsBucket),
	})
	require.NoError(t, err)
	return m
}

// put uploads body to a presigned link as a browser would, with the headers presignUpload returned (headers given
// in override replace them; an empty value drops the header).
func put(t *testing.T, url string, headers map[string]string, override map[string]string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for k, v := range override {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	return res.StatusCode
}

// removeLater deletes the objects a test stored in the shared namespace bucket when the test ends.
func removeLater(t *testing.T, m *MinIOMaterials, keys ...string) {
	t.Cleanup(func() {
		for _, k := range keys {
			_ = m.api.RemoveObject(context.Background(), m.bucket, k, minio.RemoveObjectOptions{})
		}
	})
}

func fetch(t *testing.T, link string) []byte {
	t.Helper()
	res, err := http.Get(link) //nolint:gosec,noctx // a link the store signed, in a test
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return b
}

var samples = map[string][]byte{
	"image/png":       []byte(pngBytes + "rest of the image"),
	"image/jpeg":      []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00 rest"),
	"image/webp":      []byte("RIFF\x24\x00\x00\x00WEBPVP8 rest"),
	"application/pdf": []byte("%PDF-1.7\n% rest of the document"),
}

// TestFR_CL_5_MinIOUploadAndVerify_Integration: for each accepted type, a presigned PUT stores the file, Verify
// reports the type and size from MinIO, and the download link returns the same bytes.
func TestFR_CL_5_MinIOUploadAndVerify_Integration(t *testing.T) {
	m := realStore(t)
	ctx := context.Background()
	u := ids.NewULID()
	for mime, body := range samples {
		up, err := m.PresignUpload(ctx, u, PurposeEvidence, mime, int64(len(body)))
		require.NoError(t, err)
		removeLater(t, m, up.Key)
		require.Equal(t, http.StatusOK, put(t, up.URL, up.Headers, nil, body), mime)
		got, err := m.Verify(ctx, u, []string{up.Key})
		require.NoError(t, err, mime)
		require.Equal(t, []Material{{Key: up.Key, Mime: mime, Size: int64(len(body))}}, got)
		link, err := m.DownloadURL(ctx, up.Key)
		require.NoError(t, err)
		require.Equal(t, body, fetch(t, link), mime)
	}
}

// TestFR_AC_2_MinIOCertificationMaterial_Integration (CI-B-030 (5)): an upload with purpose certification is stored
// under certification/<user_id>/; VerifyCertification accepts it with the checks of evidence (type, size); evidence's
// Verify refuses it; no download link is signed for it; a stored evidence object is refused as a certification.
func TestFR_AC_2_MinIOCertificationMaterial_Integration(t *testing.T) {
	m := realStore(t)
	ctx := context.Background()
	u := ids.NewULID()
	body := samples["application/pdf"]
	up, err := m.PresignUpload(ctx, u, PurposeCertification, "application/pdf", int64(len(body)))
	require.NoError(t, err)
	removeLater(t, m, up.Key)
	require.True(t, strings.HasPrefix(up.Key, "certification/"+u+"/"), up.Key)
	require.Equal(t, http.StatusOK, put(t, up.URL, up.Headers, nil, body))
	got, err := m.VerifyCertification(ctx, u, []string{up.Key})
	require.NoError(t, err)
	require.Equal(t, []Material{{Key: up.Key, Mime: "application/pdf", Size: int64(len(body))}}, got)
	_, err = m.Verify(ctx, u, []string{up.Key})
	require.ErrorIs(t, err, ErrMaterialInvalid)
	_, err = m.DownloadURL(ctx, up.Key)
	require.ErrorIs(t, err, ErrMaterialInvalid)
	_, err = m.VerifyCertification(ctx, ids.NewULID(), []string{up.Key})
	require.ErrorIs(t, err, ErrMaterialInvalid, "another user")
	_, err = m.VerifyCertification(ctx, u, []string{PurposeCertification.Key(u)})
	require.ErrorIs(t, err, ErrMaterialInvalid, "missing object")

	ev, err := m.PresignUpload(ctx, u, PurposeEvidence, "application/pdf", int64(len(body)))
	require.NoError(t, err)
	removeLater(t, m, ev.Key)
	require.Equal(t, http.StatusOK, put(t, ev.URL, ev.Headers, nil, body))
	_, err = m.VerifyCertification(ctx, u, []string{ev.Key})
	require.ErrorIs(t, err, ErrMaterialInvalid, "an evidence object is not a certification material")
}

// viaEdge sends a link signed for a public origin the way the Nginx edge does (`location ^~ /yt-materials/`): to the
// real MinIO at ep, path and query unchanged, Host as the browser sent it (host). It returns the status and body.
func viaEdge(t *testing.T, ep, method, link, host string, headers map[string]string, body []byte) (int, []byte) {
	t.Helper()
	u, err := url.Parse(link)
	require.NoError(t, err)
	u.Scheme, u.Host = "http", strings.TrimPrefix(strings.TrimPrefix(ep, "http://"), "https://")
	if strings.HasPrefix(ep, "https://") {
		u.Scheme = "https"
	}
	req, err := http.NewRequest(method, u.String(), bytes.NewReader(body))
	require.NoError(t, err)
	if body == nil {
		req.Body, req.ContentLength = nil, 0
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Host = host
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, b
}

// TestFR_CL_5_MinIOPublicURL_Integration (integration finding 1): links signed for a public origin (the edge,
// YT_MINIO_PUBLIC_URL) work when the request reaches MinIO with the browser's Host, as the edge passes it: the upload
// stores the file, Verify (internal endpoint) accepts it, the download returns the bytes. The Host is signed: the same
// link sent with the internal address as Host is refused, so a link only works through the origin it was signed for.
func TestFR_CL_5_MinIOPublicURL_Integration(t *testing.T) {
	internal := realStore(t)
	ep := os.Getenv("YT_TEST_MINIO_ENDPOINT")
	m, err := NewMinIOMaterials(MinIOConfig{
		Endpoint: ep, PublicURL: "https://localhost", AccessKey: os.Getenv("YT_MINIO_ACCESS_KEY"),
		SecretKey: os.Getenv("YT_MINIO_SECRET_KEY"), Region: DefaultRegion, Bucket: internal.bucket,
	})
	require.NoError(t, err)
	ctx := context.Background()
	u := ids.NewULID()
	body := samples["image/png"]
	up, err := m.PresignUpload(ctx, u, PurposeEvidence, "image/png", int64(len(body)))
	require.NoError(t, err)
	removeLater(t, internal, up.Key)
	require.True(t, strings.HasPrefix(up.URL, "https://localhost/"+internal.bucket+"/evidence/"), "signed for the public origin")

	status, _ := viaEdge(t, ep, http.MethodPut, up.URL, "localhost", up.Headers, body)
	require.Equal(t, http.StatusOK, status)
	got, err := m.Verify(ctx, u, []string{up.Key})
	require.NoError(t, err, "the server checks the object on the internal endpoint")
	require.Equal(t, []Material{{Key: up.Key, Mime: "image/png", Size: int64(len(body))}}, got)

	link, err := m.DownloadURL(ctx, up.Key)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(link, "https://localhost/"+internal.bucket+"/"+up.Key+"?"))
	status, b := viaEdge(t, ep, http.MethodGet, link, "localhost", nil, nil)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, body, b)

	status, _ = viaEdge(t, ep, http.MethodGet, link, "minio:9000", nil, nil)
	require.Equal(t, http.StatusForbidden, status, "the Host is part of the signature")
}

// TestFR_CL_5_MinIOSignedHeaders_Integration: the upload link is bound to the type and the size it was signed for:
// MinIO refuses another Content-Type, another length or a request without If-None-Match, and nothing is stored under
// the key. The link writes once: a second PUT (to replace the file after Verify) is 412 and the first file stays.
func TestFR_CL_5_MinIOSignedHeaders_Integration(t *testing.T) {
	m := realStore(t)
	ctx := context.Background()
	u := ids.NewULID()
	body := samples["image/png"]
	up, err := m.PresignUpload(ctx, u, PurposeEvidence, "image/png", int64(len(body)))
	require.NoError(t, err)
	removeLater(t, m, up.Key)
	require.Equal(t, http.StatusForbidden, put(t, up.URL, up.Headers, map[string]string{"Content-Type": "text/html"}, body), "another type")
	require.Equal(t, http.StatusForbidden, put(t, up.URL, up.Headers, nil, body[:len(body)-1]), "another size")
	// A signed header that is missing is refused before the signature check (MinIO answers 400, not 403).
	require.Contains(t, []int{http.StatusBadRequest, http.StatusForbidden},
		put(t, up.URL, up.Headers, map[string]string{"If-None-Match": ""}, body), "no If-None-Match")
	_, err = m.Verify(ctx, u, []string{up.Key})
	require.ErrorIs(t, err, ErrMaterialInvalid, "nothing was stored")

	require.Equal(t, http.StatusOK, put(t, up.URL, up.Headers, nil, body))
	other := append([]byte(pngBytes), bytes.Repeat([]byte("x"), len(body)-len(pngBytes))...)
	require.Equal(t, http.StatusPreconditionFailed, put(t, up.URL, up.Headers, nil, other), "the link writes once")
	link, err := m.DownloadURL(ctx, up.Key)
	require.NoError(t, err)
	require.Equal(t, body, fetch(t, link), "the first file stays")
}

// TestFR_CL_5_MinIOVerifyRefusals_Integration: objects that reach the bucket by other means are still refused:
// content that is not what its type says (an HTML page labelled image/png), a type outside the four, an empty
// object, one byte over 10 MB, another user's object, a missing object. Each is ErrMaterialInvalid, not unavailable.
func TestFR_CL_5_MinIOVerifyRefusals_Integration(t *testing.T) {
	m := realStore(t)
	ctx := context.Background()
	u := ids.NewULID()
	store := func(owner, contentType string, body []byte) string {
		key := MaterialKey(owner)
		_, err := m.api.PutObject(ctx, m.bucket, key, bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{ContentType: contentType})
		require.NoError(t, err)
		removeLater(t, m, key)
		return key
	}
	for name, key := range map[string]string{
		"disguised html": store(u, "image/png", []byte("<html><script>alert(1)</script></html>")),
		"svg":            store(u, "image/svg+xml", []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")),
		"empty":          store(u, "image/png", nil),
		"too large":      store(u, "application/pdf", append([]byte("%PDF-1.7\n"), make([]byte, MaxMaterialBytes-8)...)),
		"another user":   store(ids.NewULID(), "image/png", samples["image/png"]),
		"missing":        MaterialKey(u),
	} {
		_, err := m.Verify(ctx, u, []string{key})
		require.ErrorIs(t, err, ErrMaterialInvalid, name)
	}
	ok := store(u, "application/pdf", append([]byte("%PDF-1.7\n"), make([]byte, MaxMaterialBytes-9)...))
	got, err := m.Verify(ctx, u, []string{ok})
	require.NoError(t, err, "exactly 10 MB is accepted")
	require.Equal(t, int64(MaxMaterialBytes), got[0].Size)
}

// TestFR_CL_5_MaterialEvidenceEndToEnd_Integration: the whole flow on the real MinIO through the HTTP API:
// presignUpload → PUT → createEvidence with the key → 201 with the material (type and size from MinIO) → the
// download link returns the file → listEvidences shows it. Using the object again is 400 material_used; another user
// cannot use the caller's object.
func TestFR_CL_5_MaterialEvidenceEndToEnd_Integration(t *testing.T) {
	m := realStore(t)
	h := newHarnessStore(t, 0, nil, m)
	u, other := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	body := samples["image/png"]

	req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/presign",
		strings.NewReader(`{"filename":"截图.png","mime":"image/png","size_bytes":`+itoa(len(body))+`}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+u)
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "PresignResponse", w.Body.Bytes())
	var pr oapi.PresignResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pr))
	require.Equal(t, oapi.PUT, pr.Method)
	require.Equal(t, int(LinkTTL.Seconds()), pr.ExpiresIn)
	require.True(t, strings.HasPrefix(pr.ObjectKey, "evidence/"+u+"/"))
	removeLater(t, m, pr.ObjectKey)
	require.Equal(t, http.StatusOK, put(t, pr.UploadUrl, pr.Headers, nil, body))

	w = h.evidence(other, c, "", map[string]any{"stance": "refute", "body": "别人的截图", "material_keys": []string{pr.ObjectKey}})
	require.Equal(t, map[string]string{"material_keys": "material_key"}, ruleOf(t, w), "only the uploader may use it")

	w = h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "官方截图", "material_keys": []string{pr.ObjectKey}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "Evidence", w.Body.Bytes())
	var ev oapi.Evidence
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ev))
	require.Len(t, ev.Materials, 1)
	require.Equal(t, "image/png", ev.Materials[0].Mime)
	require.Equal(t, len(body), ev.Materials[0].SizeBytes)
	require.Equal(t, body, fetch(t, ev.Materials[0].DownloadUrl))
	require.Equal(t, "material", h.outbox(c)[0].Payload["source_type"])

	_, p := h.evidences("", c, "")
	require.Len(t, p.Items, 1)
	require.Equal(t, body, fetch(t, p.Items[0].Materials[0].DownloadUrl), "guests get a working link too")

	w = h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "再用一次", "material_keys": []string{pr.ObjectKey}})
	require.Equal(t, map[string]string{"material_keys": "material_used"}, ruleOf(t, w))
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

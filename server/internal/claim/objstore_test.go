package claim

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// TestFR_CL_5_MaterialKey: keys are evidence/<user_id>/<ulid>; the owner is read from the prefix only.
func TestFR_CL_5_MaterialKey(t *testing.T) {
	u := ids.NewULID()
	k := MaterialKey(u)
	require.True(t, strings.HasPrefix(k, "evidence/"+u+"/"))
	require.True(t, validMaterialKey(k), "a presigned key passes the createEvidence shape check")
	owner, ok := keyOwner(k)
	require.True(t, ok)
	require.Equal(t, u, owner)
	require.NotEqual(t, k, MaterialKey(u), "a new key each time")
	for _, bad := range []string{
		"", "evidence/", "evidence/" + u, "evidence/" + u + "/", "evidence/" + u + "/x", "evidence/x/" + ids.NewULID(),
		"materials/" + u + "/" + ids.NewULID(), "evidence/" + u + "/" + ids.NewULID() + "/more", "/evidence/" + u + "/" + ids.NewULID(),
	} {
		_, ok := keyOwner(bad)
		require.False(t, ok, bad)
	}
}

// TestFR_CL_5_MinIOConfig: defaults (public endpoint = endpoint, region us-east-1), Configured, endpoint forms.
func TestFR_CL_5_MinIOConfig(t *testing.T) {
	env := map[string]string{"YT_MINIO_ENDPOINT": "minio:9000", "YT_MINIO_ACCESS_KEY": "ak", "YT_MINIO_SECRET_KEY": "sk"} // gitleaks:allow
	c := MinIOConfigFromEnv(func(k string) string { return env[k] }, "a2-yt-materials")
	require.Equal(t, MinIOConfig{
		Endpoint: "minio:9000", PublicEndpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk", // gitleaks:allow
		Region: DefaultRegion, Bucket: "a2-yt-materials",
	}, c)
	require.True(t, c.Configured())
	env["YT_MINIO_PUBLIC_ENDPOINT"], env["YT_MINIO_REGION"] = "https://files.example.com", "cn-east-1"
	c = MinIOConfigFromEnv(func(k string) string { return env[k] }, "b")
	require.Equal(t, "https://files.example.com", c.PublicEndpoint)
	require.Equal(t, "cn-east-1", c.Region)
	for _, k := range []string{"YT_MINIO_ENDPOINT", "YT_MINIO_ACCESS_KEY", "YT_MINIO_SECRET_KEY"} {
		e := map[string]string{"YT_MINIO_ENDPOINT": "m:9000", "YT_MINIO_ACCESS_KEY": "a", "YT_MINIO_SECRET_KEY": "s"} // gitleaks:allow
		delete(e, k)
		require.False(t, MinIOConfigFromEnv(func(k string) string { return e[k] }, "b").Configured(), k)
	}
	_, err := NewMinIOMaterials(MinIOConfig{})
	require.Error(t, err)

	for in, want := range map[string]struct {
		host   string
		secure bool
	}{"m:9000": {"m:9000", false}, "http://m:9000": {"m:9000", false}, "https://files.example.com": {"files.example.com", true}, "https://f.example.com/": {"f.example.com", true}} {
		host, secure, err := endpoint(in)
		require.NoError(t, err, in)
		require.Equal(t, want.host, host, in)
		require.Equal(t, want.secure, secure, in)
	}
	for _, in := range []string{"ftp://m:9000", "https://", "https://m/path"} {
		_, _, err := endpoint(in)
		require.Error(t, err, in)
	}
}

// offline is a store whose endpoints accept no connection.
func offline(t *testing.T) *MinIOMaterials {
	t.Helper()
	m, err := NewMinIOMaterials(MinIOConfig{
		Endpoint: "127.0.0.1:1", PublicEndpoint: "https://files.example.com", AccessKey: "ak", SecretKey: "sk", // gitleaks:allow
		Region: DefaultRegion, Bucket: "a2-yt-materials",
	})
	require.NoError(t, err)
	return m
}

// TestFR_CL_5_SigningIsLocal: upload and download links are signed for the public endpoint without any request to
// MinIO (the region is set, path-style), so DownloadURL may run inside transactions. Upload links sign Content-Type
// and Content-Length, and If-None-Match: * so the link writes once; both links live 15 minutes.
func TestFR_CL_5_SigningIsLocal(t *testing.T) {
	m := offline(t)
	u := ids.NewULID()
	start := time.Now()
	up, err := m.PresignUpload(context.Background(), u, "image/png", 1234)
	require.NoError(t, err)
	owner, ok := keyOwner(up.Key)
	require.True(t, ok)
	require.Equal(t, u, owner)
	require.Equal(t, map[string]string{"Content-Type": "image/png", "If-None-Match": "*"}, up.Headers)
	require.Equal(t, LinkTTL, up.Expires)
	pu, err := url.Parse(up.URL)
	require.NoError(t, err)
	require.Equal(t, "https", pu.Scheme)
	require.Equal(t, "files.example.com", pu.Host, "browser links use the public endpoint")
	require.Equal(t, "/a2-yt-materials/"+up.Key, pu.Path)
	q := pu.Query()
	require.Equal(t, "900", q.Get("X-Amz-Expires"))
	require.Contains(t, q.Get("X-Amz-SignedHeaders"), "content-length")
	require.Contains(t, q.Get("X-Amz-SignedHeaders"), "content-type")
	require.Contains(t, q.Get("X-Amz-SignedHeaders"), "if-none-match")

	d, err := m.DownloadURL(context.Background(), up.Key)
	require.NoError(t, err)
	pd, err := url.Parse(d)
	require.NoError(t, err)
	require.Equal(t, "files.example.com", pd.Host)
	require.Equal(t, "900", pd.Query().Get("X-Amz-Expires"))
	require.Less(t, time.Since(start), time.Second, "no network round trip")
}

// TestFR_CL_5_VerifyOffline: a key outside the caller's prefix is refused before any request (ErrMaterialInvalid);
// an unreachable store is ErrMaterialsUnavailable, within the timeout.
func TestFR_CL_5_VerifyOffline(t *testing.T) {
	m := offline(t)
	u := ids.NewULID()
	_, err := m.Verify(context.Background(), u, []string{MaterialKey(ids.NewULID())})
	require.ErrorIs(t, err, ErrMaterialInvalid, "another user's key")
	_, err = m.Verify(context.Background(), u, []string{"materials/x"})
	require.ErrorIs(t, err, ErrMaterialInvalid)

	m.timeout = 500 * time.Millisecond
	start := time.Now()
	_, err = m.Verify(context.Background(), u, []string{MaterialKey(u)})
	require.ErrorIs(t, err, ErrMaterialsUnavailable)
	require.False(t, errors.Is(err, ErrMaterialInvalid))
	require.Less(t, time.Since(start), 5*time.Second)
}

// TestFR_CL_5_Sniff: the content must start with the bytes of its declared type.
func TestFR_CL_5_Sniff(t *testing.T) {
	for want, b := range map[string]string{
		"image/png": pngBytes, "image/jpeg": "\xff\xd8\xff\xe0\x00\x10JFIF\x00", "application/pdf": "%PDF-1.7\n",
		"image/webp": "RIFF\x24\x00\x00\x00WEBPVP8 ", "": "<html><script>alert(1)</script>",
	} {
		require.Equal(t, want, sniff([]byte(b)), want)
	}
	require.Equal(t, "", sniff([]byte("RIFF\x24\x00\x00\x00WAVE")), "RIFF but not WebP")
}

// pngBytes starts with the PNG signature and an IHDR chunk.
const pngBytes = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"

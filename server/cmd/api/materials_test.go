package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// fakeClaimMaterials is a claim.MaterialVerifier without MinIO: every key is a 1 KiB PNG unless err is set.
type fakeClaimMaterials struct{ err error }

func (f fakeClaimMaterials) Verify(_ context.Context, _ string, keys []string) ([]claim.Material, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]claim.Material, 0, len(keys))
	for _, k := range keys {
		out = append(out, claim.Material{Key: k, Mime: "image/png", Size: 1024})
	}
	return out, nil
}

func (f fakeClaimMaterials) DownloadURL(_ context.Context, key string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return "https://minio.test/" + key, nil
}

// bountyMaterials hands claim's materials to module bounty unchanged and translates the two error kinds, keeping the
// cause (CI-C-005 (1)); with no object store (claim.NoMaterials) bounty materials are refused as unavailable.
func TestFR_BT_4_BountyMaterialsAdapter(t *testing.T) {
	ctx := context.Background()
	ms, err := bountyMaterials{fakeClaimMaterials{}}.Verify(ctx, "U1", []string{"a", "b"})
	require.NoError(t, err)
	assert.Equal(t, []bounty.Material{{Key: "a", Mime: "image/png", Size: 1024}, {Key: "b", Mime: "image/png", Size: 1024}}, ms)
	u, err := bountyMaterials{fakeClaimMaterials{}}.DownloadURL(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, "https://minio.test/a", u)

	for _, tc := range []struct{ in, want error }{
		{fmt.Errorf("material 0: %w", claim.ErrMaterialInvalid), bounty.ErrMaterialInvalid},
		{fmt.Errorf("down: %w", claim.ErrMaterialsUnavailable), bounty.ErrMaterialsUnavailable},
	} {
		_, err := bountyMaterials{fakeClaimMaterials{err: tc.in}}.Verify(ctx, "U1", []string{"a"})
		assert.ErrorIs(t, err, tc.want)
		assert.ErrorIs(t, err, tc.in, "the cause is kept")
		_, err = bountyMaterials{fakeClaimMaterials{err: tc.in}}.DownloadURL(ctx, "a")
		assert.ErrorIs(t, err, tc.want)
	}
	other := errors.New("boom")
	_, err = bountyMaterials{fakeClaimMaterials{err: other}}.Verify(ctx, "U1", []string{"a"})
	assert.Equal(t, other, err)

	_, err = bountyMaterials{claim.NoMaterials{}}.Verify(ctx, "U1", []string{"a"})
	assert.ErrorIs(t, err, bounty.ErrMaterialsUnavailable)
}

// TestFR_CL_5_MaterialStorePublicURL (integration finding 1): YT_MINIO_PUBLIC_URL, as written in .env and normalised
// by config.Load, reaches the presigner through materialStore: links go to that origin under /yt-materials/. With a
// namespace and no public URL they stay on YT_MINIO_ENDPOINT, and a namespace with a public URL is logged as a WARN.
// TestFR_AC_2_PrefixRuleThroughAdapters (CI-B-030 (5), review finding 1): with the real store, a certification key is
// refused as a bounty submission material and gets no download link; an evidence key is refused as a certification
// material. All refusals happen before any request (the endpoint accepts no connection).
func TestFR_AC_2_PrefixRuleThroughAdapters(t *testing.T) {
	m, err := claim.NewMinIOMaterials(claim.MinIOConfig{
		Endpoint: "127.0.0.1:1", PublicURL: "https://files.example.com", AccessKey: "ak", SecretKey: "sk", // gitleaks:allow
		Region: claim.DefaultRegion, Bucket: "yt-materials",
	})
	require.NoError(t, err)
	ctx := context.Background()
	u := ids.NewULID()
	certKey := claim.PurposeCertification.Key(u)

	_, err = bountyMaterials{m}.Verify(ctx, u, []string{certKey})
	require.ErrorIs(t, err, bounty.ErrMaterialInvalid, "a certification key is not a submission material")
	_, err = bountyMaterials{m}.DownloadURL(ctx, certKey)
	require.ErrorIs(t, err, bounty.ErrMaterialInvalid, "no link for a certification key")
	err = accountCertMaterials{m}.VerifyCertification(ctx, u, []string{claim.MaterialKey(u)})
	require.ErrorIs(t, err, account.ErrMaterialInvalid, "an evidence key is not a certification material")
	err = accountCertMaterials{claim.NoMaterials{}}.VerifyCertification(ctx, u, []string{certKey})
	require.ErrorIs(t, err, account.ErrMaterialsUnavailable)
}

func TestFR_CL_5_MaterialStorePublicURL(t *testing.T) {
	old, oldTimeout := getenv, bucketCheckTimeout
	t.Cleanup(func() { getenv, bucketCheckTimeout = old, oldTimeout })
	bucketCheckTimeout = 50 * time.Millisecond
	getenv = func(k string) string {
		return map[string]string{
			"YT_MINIO_ENDPOINT": "127.0.0.1:1", "YT_MINIO_ACCESS_KEY": "ak", "YT_MINIO_SECRET_KEY": fakeMinIOSecret, // gitleaks:allow
		}[k]
	}
	t.Setenv("YT_PG_DSN", "postgres://unused")
	t.Setenv("YT_MINIO_PUBLIC_URL", "HTTPS://LocalHost:443/")
	cfg, err := config.Load("api")
	require.NoError(t, err)

	link := func(nsp ns.NS, publicURL string) (*url.URL, string) {
		var buf bytes.Buffer
		_, up, _ := materialStore(nsp, publicURL, slog.New(slog.NewJSONHandler(&buf, nil)))
		require.NotNil(t, up)
		u, err := up.PresignUpload(context.Background(), ids.NewULID(), claim.PurposeEvidence, "image/png", 10)
		require.NoError(t, err)
		l, err := url.Parse(u.URL)
		require.NoError(t, err)
		return l, buf.String()
	}

	l, logs := link("", cfg.MinIOPublicURL)
	assert.Equal(t, "https", l.Scheme)
	assert.Equal(t, "localhost", l.Host, "the browser's Host for https://localhost")
	assert.True(t, strings.HasPrefix(l.Path, "/yt-materials/evidence/"), l.Path)
	assert.NotContains(t, logs, "YT_MINIO_PUBLIC_URL is set in a namespace")

	l, logs = link("a2", "")
	assert.Equal(t, "http", l.Scheme)
	assert.Equal(t, "127.0.0.1:1", l.Host, "no public URL: unchanged")
	assert.True(t, strings.HasPrefix(l.Path, "/a2-yt-materials/evidence/"), l.Path)
	assert.NotContains(t, logs, "YT_MINIO_PUBLIC_URL is set in a namespace")

	_, logs = link("a2", cfg.MinIOPublicURL)
	assert.Contains(t, logs, "YT_MINIO_PUBLIC_URL is set in a namespace")
	assert.NotContains(t, logs, fakeMinIOSecret, "the secret is never logged")
}

// fakeMinIOSecret is distinctive, so any leak into a log line (a value or inside error text) is found.
const fakeMinIOSecret = "fake-minio-secret-7Qx2" // gitleaks:allow

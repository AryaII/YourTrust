package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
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

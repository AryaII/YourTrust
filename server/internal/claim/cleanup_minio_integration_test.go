//go:build integration

package claim

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// TestUploadCleanup_MinIOListAndRemove_Integration (CI-O-012 (3)): MinIOMaterials as the job's ObjectSweeper on the
// namespace bucket. ListObjects returns keys in order with their modification time, stops at limit and reports
// more, resumes after startAfter; RemoveObject deletes one object, and a missing key is not an error.
func TestUploadCleanup_MinIOListAndRemove_Integration(t *testing.T) {
	m := realStore(t)
	ctx := context.Background()
	prefix := "evidence/" + ids.NewULID() + "/" // a prefix no other test writes to
	keys := []string{prefix + "a", prefix + "b", prefix + "c"}
	for _, k := range keys {
		body := []byte(pngBytes)
		_, err := m.api.PutObject(ctx, m.bucket, k, bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{ContentType: "image/png"})
		require.NoError(t, err)
	}
	removeLater(t, m, keys...)

	objs, more, err := m.ListObjects(ctx, prefix, "", 2)
	require.NoError(t, err)
	assert.True(t, more)
	require.Len(t, objs, 2)
	assert.Equal(t, []string{keys[0], keys[1]}, []string{objs[0].Key, objs[1].Key})
	assert.WithinDuration(t, time.Now(), objs[0].Modified, 5*time.Minute, "the store's modification time")

	objs, more, err = m.ListObjects(ctx, prefix, objs[1].Key, 2)
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, objs, 1)
	assert.Equal(t, keys[2], objs[0].Key)

	require.NoError(t, m.RemoveObject(ctx, keys[1]))
	require.NoError(t, m.RemoveObject(ctx, keys[1]), "a missing key is not an error")
	objs, more, err = m.ListObjects(ctx, prefix, "", 10)
	require.NoError(t, err)
	assert.False(t, more)
	assert.Len(t, objs, 2)
}

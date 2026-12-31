//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestUploadCleanup_Wiring_Integration (CI-O-012 (3)): the job asks all three modules whose records refer to uploads,
// and each query runs on one pool connection, the way UploadCleanup calls it (no transaction). The job itself is not
// run here: its advisory lock is shared with the clean-up tests of module claim on the same database.
func TestUploadCleanup_Wiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	refs := uploadRefs()
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, r.Name)
	}
	assert.Equal(t, []string{"evidence", "certification", "bounty_submission"}, names)

	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	keys := []string{claim.PurposeEvidence.Key(ids.NewULID()), claim.PurposeCertification.Key(ids.NewULID())}
	for _, r := range refs {
		got, err := r.Refs(ctx, conn, keys)
		require.NoError(t, err, r.Name)
		assert.Empty(t, got, "%s: keys nobody stored", r.Name)
	}
}

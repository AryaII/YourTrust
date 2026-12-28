//go:build integration

package claim

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_BT_11_VerifyFacts_Integration (CI-A-030 (2)): VerifyFacts returns the claim's title and the evidence_hash
// getClaimEvidenceSnapshot computes (the evidence route accepts it; folded evidence is left out; a body change gives a
// new hash), serves a folded claim, answers ErrNotFound for an unknown id, and runs on the caller's transaction.
func TestFR_BT_11_VerifyFacts_Integration(t *testing.T) {
	s := newSnapEnv(t, 0)
	ctx := context.Background()
	c := testenv.NewClaim(t, s.pool, s.user, false)
	title := c.Title

	gotTitle, hash, err := VerifyFacts(ctx, s.pool, c.ID)
	require.NoError(t, err)
	require.Equal(t, title, gotTitle)
	require.Equal(t, EvidenceHash(nil), hash, "no evidence: the hash of the empty string")

	link := "https" + "://example.com/a"
	active, folded := ids.NewULID(), ids.NewULID()
	s.evidence(active, c.ID, "support", "有效证据", "active", &link)
	s.evidence(folded, c.ID, "refute", "已折叠", "folded", nil)
	_, hash, err = VerifyFacts(ctx, s.pool, c.ID)
	require.NoError(t, err)
	require.Equal(t, EvidenceHash([]SnapshotItem{{EvidenceID: active, Stance: "support", Body: "有效证据"}}), hash)
	snap, err := SnapshotOn(ctx, s.pool, c.ID)
	require.NoError(t, err)
	require.Equal(t, snap.EvidenceHash, hash, "the same hash as getClaimEvidenceSnapshot")
	w, _ := s.get(c.ID, hash)
	require.Equal(t, http.StatusOK, w.Code, "the evidence route accepts the hash")

	s.exec(`UPDATE evidences SET body = body || '。' WHERE id = $1`, active)
	_, changed, err := VerifyFacts(ctx, s.pool, c.ID)
	require.NoError(t, err)
	require.NotEqual(t, hash, changed)
	w, _ = s.get(c.ID, hash)
	require.Equal(t, http.StatusConflict, w.Code, "the old hash is stale for the route too")

	fc := testenv.NewClaim(t, s.pool, s.user, true)
	_, _, err = VerifyFacts(ctx, s.pool, fc.ID)
	require.NoError(t, err, "a folded claim is served")

	_, _, err = VerifyFacts(ctx, s.pool, ids.NewULID())
	require.ErrorIs(t, err, ErrNotFound)

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	txTitle, txHash, err := VerifyFacts(ctx, tx, c.ID)
	require.NoError(t, err)
	require.Equal(t, title, txTitle)
	require.Equal(t, changed, txHash)
}

// TestFR_BT_11_VerifyFactsPoolOfTwo_Integration: VerifyFacts takes no second connection inside the caller's
// transaction (AGENTS.md §8): 12 parallel transactions on a pool of 2 all finish.
func TestFR_BT_11_VerifyFactsPoolOfTwo_Integration(t *testing.T) {
	s := newSnapEnv(t, 2)
	ctx := context.Background()
	c := testenv.NewClaim(t, s.pool, s.user, false)
	s.evidence(ids.NewULID(), c.ID, "support", "证据", "active", nil)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, _, err = VerifyFacts(ctx, tx, c.ID)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}

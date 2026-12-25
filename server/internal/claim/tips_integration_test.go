//go:build integration

package claim

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// recordingTips is a Tips that records what listEvidences asks for and reads on the transaction it is given.
type recordingTips struct {
	asked  [][]string
	totals map[string]int64
	err    error
}

func (r *recordingTips) Totals(ctx context.Context, tx pgx.Tx, evidenceIDs []string) (map[string]int64, error) {
	r.asked = append(r.asked, append([]string(nil), evidenceIDs...))
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil { // the list's transaction is still open
		return nil, err
	}
	return r.totals, r.err
}

// TestFR_CL_6_EvidenceTipsTotalPerPage_Integration (CI-A-016 (3)): listEvidences asks Tips once per page, with
// exactly the ids of that page, on its own transaction; the service holds a pool of ONE connection, so any second
// pool connection taken around the call would block for ever (AGENTS.md §8). The totals are filled per item (absent
// = 0), and an error of Tips fails the list instead of answering 0.
func TestFR_CL_6_EvidenceTipsTotalPerPage_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	author := testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, author, false).ID
	base := time.Now().UTC().Add(-time.Hour)
	evs := make([]string, 3) // evs[2] is the newest, so page 1 of size 2 = evs[2], evs[1]
	for i := range evs {
		evs[i] = ids.NewULID()
		_, err := pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at)
			VALUES ($1, $2, $3, 'support', '证据', 'https://example.org/e', $4)`,
			evs[i], claimID, author, base.Add(time.Duration(i)*time.Minute))
		require.NoError(t, err)
	}
	rec := &recordingTips{totals: map[string]int64{evs[2]: 7, evs[0]: 9}}
	svc := NewService(Deps{
		Pool: pool, Clock: clock.Real{}, Log: logging.NewTo(io.Discard, "api-server", "error"),
		Users: account.Directory{}, Tips: rec,
	})

	done := make(chan struct{})
	var p1, p2 EvidenceList
	var e1, e2 error
	go func() {
		defer close(done)
		p1, e1 = svc.Evidences(ctx, Viewer{}, claimID, PageQuery{Page: 1, PageSize: 2})
		p2, e2 = svc.Evidences(ctx, Viewer{}, claimID, PageQuery{Page: 2, PageSize: 2})
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("listEvidences blocked on a pool of 1 connection: a second connection was taken")
	}
	require.NoError(t, e1)
	require.NoError(t, e2)
	require.Equal(t, [][]string{{evs[2], evs[1]}, {evs[0]}}, rec.asked, "one call per page, only that page's ids")
	require.Len(t, p1.Items, 2)
	require.Equal(t, 7, p1.Items[0].TipsTotal)
	require.Equal(t, 0, p1.Items[1].TipsTotal, "no tip = 0")
	require.Equal(t, 9, p2.Items[0].TipsTotal)

	rec.err = errors.New("tips down")
	_, err = svc.Evidences(ctx, Viewer{}, claimID, PageQuery{Page: 1, PageSize: 2})
	require.ErrorContains(t, err, "tip totals")
}

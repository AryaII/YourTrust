//go:build integration

package claim

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_5_Migration0003Duplicates_Integration (CI-B-006 (5)): the files of migration 0003 run on a database that
// already holds the same object_key on several rows (development databases, from tests written before the rule).
// The up file keeps the oldest row per key, suffixes the others with '#dup-<id>' (no row is deleted), and adds the
// unique constraint; the down file drops it and restores the keys. Runs in a scratch schema inside a transaction that
// is rolled back, so the shared database is not touched.
func TestFR_CL_5_Migration0003Duplicates_Integration(t *testing.T) {
	pool := testenv.PG(t)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "migrations", name))
		require.NoError(t, err)
		return string(b)
	}
	up, down := read("0003_evidence_material_unique.up.sql"), read("0003_evidence_material_unique.down.sql")

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	schema := "t0003_" + ids.NewULID()[16:]
	_, err = tx.Exec(ctx, `CREATE SCHEMA `+schema+`; SET LOCAL search_path TO `+schema+`;
CREATE TABLE evidence_materials (id char(26) PRIMARY KEY, object_key text NOT NULL, created_at timestamptz NOT NULL)`)
	require.NoError(t, err)
	a1, a2, a3, b1 := "01AAAAAAAAAAAAAAAAAAAAAAA1", "01AAAAAAAAAAAAAAAAAAAAAAA2", "01AAAAAAAAAAAAAAAAAAAAAAA3", "01AAAAAAAAAAAAAAAAAAAAAAB1"
	_, err = tx.Exec(ctx, `INSERT INTO evidence_materials VALUES
($1, 'evidence/u/a', now() - interval '3 s'), ($2, 'evidence/u/a', now() - interval '2 s'),
($3, 'evidence/u/a', now() - interval '1 s'), ($4, 'evidence/u/b', now())`, a1, a2, a3, b1)
	require.NoError(t, err)

	keys := func() map[string]string {
		rows, err := tx.Query(ctx, `SELECT id, object_key FROM evidence_materials`)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, k string
			require.NoError(t, rows.Scan(&id, &k))
			out[id] = k
		}
		return out
	}
	_, err = tx.Exec(ctx, up)
	require.NoError(t, err, "up runs on duplicate keys")
	require.Equal(t, map[string]string{
		a1: "evidence/u/a", a2: "evidence/u/a#dup-" + a2, a3: "evidence/u/a#dup-" + a3, b1: "evidence/u/b",
	}, keys(), "the oldest keeps the key, no row is deleted")

	_, err = tx.Exec(ctx, `SAVEPOINT s`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO evidence_materials VALUES ('01AAAAAAAAAAAAAAAAAAAAAAC1', 'evidence/u/b', now())`)
	require.Error(t, err, "the constraint refuses a second use")
	_, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT s`)
	require.NoError(t, err)

	_, err = tx.Exec(ctx, down)
	require.NoError(t, err)
	require.Equal(t, map[string]string{a1: "evidence/u/a", a2: "evidence/u/a", a3: "evidence/u/a", b1: "evidence/u/b"}, keys(), "down restores the keys")
	_, err = tx.Exec(ctx, up)
	require.NoError(t, err, "up again after down")
}

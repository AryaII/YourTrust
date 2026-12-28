//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// The counting rules of README.md ("What db_queries counts"), each pinned by a test: other modules' tests compare
// these numbers, so a change here is a change for them.
func TestStatsIntegration_Rules(t *testing.T) {
	pool := testenv.PG(t)
	one := func(ctx context.Context) {
		var x int
		require.NoError(t, pool.QueryRow(ctx, "SELECT 1").Scan(&x))
	}

	t.Run("each Exec, Query and QueryRow is one", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			one(ctx)
			_, err := pool.Exec(ctx, "SELECT 1")
			require.NoError(t, err)
			rows, err := pool.Query(ctx, "SELECT g FROM generate_series(1, 5) g")
			require.NoError(t, err)
			rows.Close()
		})
		require.Equal(t, int64(3), n)
	})

	t.Run("BEGIN and COMMIT count", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "SELECT 1")
				return err
			}))
		})
		require.Equal(t, int64(3), n)
	})

	t.Run("ROLLBACK counts", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "SELECT 1")
				require.NoError(t, err)
				return context.Canceled
			})
			require.ErrorIs(t, err, context.Canceled)
		})
		require.Equal(t, int64(3), n)
	})

	t.Run("each statement of a batch is one", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			b := &pgx.Batch{}
			for i := 0; i < 4; i++ {
				b.Queue("SELECT 1")
			}
			require.NoError(t, pool.SendBatch(ctx, b).Close())
		})
		require.Equal(t, int64(4), n)
	})

	t.Run("a failing batch counts every queued statement", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			b := &pgx.Batch{}
			b.Queue("SELECT 1")
			b.Queue("SELECT * FROM no_such_table_ci_o_007")
			b.Queue("SELECT 1")
			b.Queue("SELECT 1")
			require.Error(t, pool.SendBatch(ctx, b).Close())
		})
		require.Equal(t, int64(4), n)
	})

	t.Run("a failed statement counts", func(t *testing.T) {
		n := testenv.Statements(t, func(ctx context.Context) {
			_, err := pool.Exec(ctx, "SELECT * FROM no_such_table_ci_o_007")
			require.Error(t, err)
		})
		require.Equal(t, int64(1), n)
	})

	t.Run("another context is not counted", func(t *testing.T) {
		n := testenv.Statements(t, func(context.Context) { one(context.Background()) })
		require.Equal(t, int64(0), n)
	})

	t.Run("a second run of the same statement counts the same (prepared-statement cache)", func(t *testing.T) {
		sql := "SELECT 1 + $1::int"
		first := testenv.Statements(t, func(ctx context.Context) {
			var x int
			require.NoError(t, pool.QueryRow(ctx, sql, 41).Scan(&x))
		})
		second := testenv.Statements(t, func(ctx context.Context) {
			var x int
			require.NoError(t, pool.QueryRow(ctx, sql, 41).Scan(&x))
		})
		require.Equal(t, int64(1), first)
		require.Equal(t, first, second)
	})

	t.Run("nested Stats both count", func(t *testing.T) {
		var inner int64
		outer := testenv.Statements(t, func(ctx context.Context) {
			one(ctx)
			ictx, st := db.WithStats(ctx)
			one(ictx)
			inner = st.Queries()
		})
		require.Equal(t, int64(1), inner)
		require.Equal(t, int64(2), outer)
	})
}

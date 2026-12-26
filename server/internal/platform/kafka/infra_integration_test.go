//go:build integration

package kafka

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// Against a real PostgreSQL: a deadline that passes after the query was sent (statement_timeout, or the context's
// deadline while the server works) is not an infrastructure error, so it counts (CI-D-006 (3)); a reachable database
// that answers is not infrastructure either.
func TestNfrMq_IntegrationDeadlineAfterSendIsNotInfrastructure(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()

	t.Run("statement_timeout 57014", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `SET LOCAL statement_timeout = '50ms'`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `SELECT pg_sleep(2)`)
		require.Error(t, err)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, "57014", pgErr.Code)
		_, ok := Infrastructure(err)
		assert.False(t, ok, err.Error())
	})
	t.Run("context deadline while the query runs", func(t *testing.T) {
		qctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, err := pool.Exec(qctx, `SELECT pg_sleep(2)`)
		require.Error(t, err)
		dep, ok := Infrastructure(err)
		assert.False(t, ok, "%s: %s", dep, err.Error())
	})
	t.Run("division by zero", func(t *testing.T) {
		_, err := pool.Exec(ctx, `SELECT 1/0`)
		require.Error(t, err)
		_, ok := Infrastructure(err)
		assert.False(t, ok)
	})
}

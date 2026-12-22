//go:build integration

package kafka

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// relayTestLockKey serialises every integration test that drives an outbox relay, across test packages (go test runs
// packages in parallel against one database): without it, one test's relay would send, or mark sent, the rows another
// test is watching. cmd/worker's tests use the same number.
const relayTestLockKey int64 = 0x79742d72656c7474 // "yt-reltt"

// serializeRelayTests holds the lock on its own connection until the test ends.
func serializeRelayTests(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, relayTestLockKey)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, relayTestLockKey)
		conn.Release()
	})
}

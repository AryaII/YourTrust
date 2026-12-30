//go:build integration

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// CI-O-010: the worker's listener exports outbox_pending (counted at scrape time; no relay runs in this test, so the
// number is the one read just before) and db_pool_connections of its pool, next to the shared metrics. Registered
// once per process: this is the only test of the binary that calls startMetrics.
func TestMetrics_WorkerExportsOutboxPendingAndPool_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ms, err := startMetrics("127.0.0.1:0", pool, logging.NewTo(io.Discard, "worker", "info"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })

	n, err := outbox.CountPending(context.Background(), pool)
	require.NoError(t, err)
	resp, err := http.Get("http://" + ms.Addr() + metrics.Path) //nolint:noctx // test
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	body := string(b)
	require.Contains(t, body, fmt.Sprintf("outbox_pending %d\n", n))
	require.Contains(t, body, `db_pool_connections{state="max"} `)
	require.Contains(t, body, `db_pool_connections{state="idle"} `)
	require.Contains(t, body, "go_goroutines ")
}

// With YT_METRICS_ADDR empty nothing listens, but the gauges are registered and the worker starts.
func TestMetrics_WorkerOffWhenEmpty(t *testing.T) {
	ms, err := metrics.Start("", logging.NewTo(io.Discard, "worker", "info"))
	require.NoError(t, err)
	require.Nil(t, ms)
}

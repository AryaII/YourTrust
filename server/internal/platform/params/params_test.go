package params

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// oneRow answers every GetParam with value and counts the reads.
type oneRow struct {
	value string
	reads int
}

func (o *oneRow) Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (o *oneRow) Query(context.Context, string, ...interface{}) (pgx.Rows, error) { return nil, nil }
func (o *oneRow) QueryRow(context.Context, string, ...interface{}) pgx.Row {
	o.reads++
	return row(o.value)
}

type row string

func (r row) Scan(dest ...any) error {
	*(dest[0].(*[]byte)) = []byte(r)
	return nil
}

func cacheCount(result string) float64 {
	return metrics.Value("cache_requests_total", map[string]string{"cache": CacheName, "result": result})
}

// CI-O-010 (3): every value read counts one hit or one miss of cache_requests_total{cache="config_params"}: the first
// read and the read after TTL are misses (they query), the reads in between are hits.
func TestMetrics_ParamsCacheHitsAndMisses(t *testing.T) {
	db, clk := &oneRow{value: "7"}, clock.NewFake(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC))
	r := New(db, clk)
	hits, misses := cacheCount("hit"), cacheCount("miss")
	for range 3 {
		n, err := r.Int(context.Background(), "k")
		require.NoError(t, err)
		require.Equal(t, int64(7), n)
	}
	clk.Advance(TTL)
	_, err := r.Int(context.Background(), "k")
	require.NoError(t, err)
	require.Equal(t, 2, db.reads)
	require.Equal(t, misses+2, cacheCount("miss"))
	require.Equal(t, hits+2, cacheCount("hit"))
}

func TestParseInt(t *testing.T) {
	for raw, want := range map[string]int64{"1": 1, "10000": 10000, " 30 ": 30, "-2": -2} {
		n, err := parseInt([]byte(raw))
		require.NoError(t, err, raw)
		require.Equal(t, want, n)
	}
	for _, raw := range []string{"1.5", `"10"`, "null", "[1]", "", "1e3"} {
		_, err := parseInt([]byte(raw))
		require.Error(t, err, raw)
	}
}

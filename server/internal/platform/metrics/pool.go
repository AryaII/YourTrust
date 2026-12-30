package metrics

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// PoolStates are the values of the state label of db_pool_connections: acquired (in use by a request or a job),
// idle (open and free), constructing (being opened). Their sum is the number of connections the pool holds or is
// opening; max is the pool's limit (YT_PG_DSN pool_max_conns), exported as state="max" so a dashboard can show the
// share in use without a second metric.
var PoolStates = []string{"acquired", "idle", "constructing", "max"}

var poolDesc = prometheus.NewDesc("db_pool_connections",
	"Connections of the PostgreSQL pool by state (acquired, idle, constructing; max is the pool's limit).",
	[]string{"state"}, nil)

type poolCollector struct{ pool *pgxpool.Pool }

// RegisterPool adds db_pool_connections{state} for pool, read from pool.Stat() at scrape time (no query is sent).
// Call it once per process with the process's pool; a second call returns an error.
func RegisterPool(pool *pgxpool.Pool) error {
	return Registry.Register(poolCollector{pool: pool})
}

func (c poolCollector) Describe(ch chan<- *prometheus.Desc) { ch <- poolDesc }

func (c poolCollector) Collect(ch chan<- prometheus.Metric) {
	st := c.pool.Stat()
	for i, v := range []int32{st.AcquiredConns(), st.IdleConns(), st.ConstructingConns(), st.MaxConns()} {
		ch <- prometheus.MustNewConstMetric(poolDesc, prometheus.GaugeValue, float64(v), PoolStates[i])
	}
}

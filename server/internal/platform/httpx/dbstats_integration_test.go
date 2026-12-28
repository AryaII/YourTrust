//go:build integration

package httpx

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestAccessLogDBStatsIntegration: against the real pool, a handler that sends N statements logs db_queries N
// (CI-O-007), here 3 plain statements, then a transaction of one statement (BEGIN, the statement, COMMIT: 3 more).
func TestAccessLogDBStatsIntegration(t *testing.T) {
	pool := testenv.PG(t)
	var buf bytes.Buffer
	e := NewEngine(logging.NewTo(&buf, "api-server", "info"))
	e.GET("/n", func(c *gin.Context) {
		ctx := c.Request.Context()
		for i := 0; i < 3; i++ {
			var one int
			if err := pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
				WriteError(c, err)
				return
			}
		}
		if err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "SELECT 1")
			return err
		}); err != nil {
			WriteError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
	require.Equal(t, http.StatusNoContent, do(e, http.MethodGet, "/n", nil).Code)
	m := requestLine(t, &buf)
	require.Equal(t, float64(6), m["db_queries"])
	require.Greater(t, m["db_ms"].(float64), float64(0))
}

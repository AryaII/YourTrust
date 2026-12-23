//go:build integration

package skeleton

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrSkel_MigrationsRoundTrip_Integration: 迁移可回滚. Every migration file runs for real in a throwaway schema
// of the test database (the shared `public` schema and golang-migrate's bookkeeping are not touched): all up, then from
// the newest down to the oldest each step goes down, up again and down again, which must leave the schema empty;
// then all up once more, with the 44 tables and 85 parameters of db/schema-overview.md. CI's db job does the same
// with psql (`make db-test`) and with the Go runner (`make migrate-down` once per migration).
func TestNfrSkel_MigrationsRoundTrip_Integration(t *testing.T) {
	pool := testenv.PG(t) // skips without YT_TEST_PG_DSN; migrates `public` up, so pg_trgm already lives there
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	schema := "nfrskel_" + strings.ToLower(ids.NewULID())
	_, err := pool.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	})

	// Up migrations need `public` on the search path (pg_trgm's gin_trgm_ops lives there); down migrations must not
	// have it: once a down has removed an object from the throwaway schema, a later `DROP ... IF EXISTS` of the same
	// name would fall through to the shared schema (0004 drops its sequence after the column that owns it).
	connect := func(searchPath string) *pgx.Conn {
		t.Helper()
		cfg := pool.Config().ConnConfig.Copy()
		cfg.RuntimeParams["search_path"] = searchPath
		c, err := pgx.ConnectConfig(ctx, cfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		return c
	}
	upConn, downConn := connect(schema+", public"), connect(schema)
	conn := downConn // for the catalog queries

	run := func(c *pgx.Conn, label, sql string) {
		t.Helper()
		// simple protocol: the whole file in one implicit transaction, as golang-migrate and psql run it
		_, err := c.PgConn().Exec(ctx, sql).ReadAll()
		require.NoError(t, err, label)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, conn.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	objects := func(ns string) int { // relations, functions and types (domains, enums, composites, arrays)
		return count(`SELECT (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1)
			+ (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1)
			+ (SELECT count(*) FROM pg_type y JOIN pg_namespace n ON n.oid = y.typnamespace WHERE n.nspname = $1)`, ns)
	}
	publicBefore := objects("public")
	tables := func() int {
		return count(`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind IN ('r','p') AND NOT c.relispartition`, schema)
	}

	overview := readRepoFile(t, "db", "schema-overview.md")
	m := regexp.MustCompile(`Tables: (\d+)`).FindStringSubmatch(overview)
	require.NotNil(t, m)
	wantTables, _ := strconv.Atoi(m[1])
	m = regexp.MustCompile("`config_params` / `config_versions`: (\\d+) parameters").FindStringSubmatch(overview)
	require.NotNil(t, m)
	wantParams, _ := strconv.Atoi(m[1])

	migs := loadMigrations(t)
	upAll := func(round string) {
		t.Helper()
		for _, mg := range migs {
			run(upConn, round+" up "+mg.name, mg.up)
		}
		require.Equal(t, wantTables, tables(), round+": tables after all up migrations")
		require.Equal(t, wantParams, count(`SELECT count(*) FROM `+pgx.Identifier{schema, "config_params"}.Sanitize()),
			round+": seeded config_params")
	}

	upAll("first")
	for i := len(migs) - 1; i >= 0; i-- {
		mg := migs[i]
		run(downConn, "down "+mg.name, mg.down)
		run(upConn, "re-up "+mg.name, mg.up) // the down left nothing that blocks the up
		run(downConn, "down again "+mg.name, mg.down)
	}
	require.Zero(t, objects(schema), "down migrations left objects in the schema")
	upAll("second")
	require.Equal(t, publicBefore, objects("public"), "the round trip must not change the shared public schema")
}

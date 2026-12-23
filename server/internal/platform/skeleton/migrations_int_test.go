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
// of the test database: all up, then from the newest down to the oldest each step goes down, up again and down
// again, which must leave the schema empty; then all up once more, with the 44 tables and 85 parameters of
// db/schema-overview.md. CI's db job does the same with psql (`make db-test`) and with the Go runner (`make
// migrate-down` once per migration).
//
// The whole run is one explicit transaction that is rolled back (PostgreSQL DDL is transactional; no migration has
// its own BEGIN/COMMIT or CONCURRENTLY), so even a migration whose name resolution fell through to the shared `public`
// schema could not change it. A fingerprint of `public` is compared too, so such a fall-through fails the test.
func TestNfrSkel_MigrationsRoundTrip_Integration(t *testing.T) {
	pool := testenv.PG(t) // skips without YT_TEST_PG_DSN; migrates `public` up, so pg_trgm already lives there
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }() // nothing of this test is ever committed

	schema := "nfrskel_" + strings.ToLower(ids.NewULID())
	_, err = tx.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)

	// Up migrations need `public` on the search path (pg_trgm's gin_trgm_ops lives there); down migrations must not
	// have it: once a down has removed an object from the throwaway schema, a later `DROP ... IF EXISTS` of the same
	// name would fall through to the shared schema (0004 drops its sequence after the column that owns it).
	run := func(searchPath, label, sql string) {
		t.Helper()
		_, err := tx.Exec(ctx, "SET LOCAL search_path TO "+searchPath)
		require.NoError(t, err)
		// simple protocol: the whole file as one multi-statement string, as golang-migrate and psql send it
		_, err = tx.Conn().PgConn().Exec(ctx, sql).ReadAll()
		require.NoError(t, err, label)
	}
	up := func(label, sql string) { run(schema+", public", label, sql) }
	down := func(label, sql string) { run(schema, label, sql) }

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	objects := func(ns string) int { // relations, functions and types (domains, enums, composites, arrays)
		return count(`SELECT (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1)
			+ (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1)
			+ (SELECT count(*) FROM pg_type y JOIN pg_namespace n ON n.oid = y.typnamespace WHERE n.nspname = $1)`, ns)
	}
	// fingerprint of `public`: oid and name of every relation, column, function, type and constraint
	// (a drop followed by a re-create changes the oid, so it does not cancel out)
	fingerprint := func() string {
		t.Helper()
		var s string
		require.NoError(t, tx.QueryRow(ctx, `SELECT coalesce(md5(string_agg(x, ',' ORDER BY x)), '') FROM (
			SELECT 'c' || c.oid || c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public'
			UNION ALL SELECT 'p' || p.oid || p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public'
			UNION ALL SELECT 't' || y.oid || y.typname FROM pg_type y JOIN pg_namespace n ON n.oid = y.typnamespace WHERE n.nspname = 'public'
			UNION ALL SELECT 'a' || a.attrelid || a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND a.attnum > 0 AND NOT a.attisdropped
			UNION ALL SELECT 'k' || k.oid || k.conname FROM pg_constraint k JOIN pg_namespace n ON n.oid = k.connamespace WHERE n.nspname = 'public'
		) o(x)`).Scan(&s))
		return s
	}
	publicBefore := fingerprint()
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
			up(round+" up "+mg.name, mg.up)
		}
		require.Equal(t, wantTables, tables(), round+": tables after all up migrations")
		require.Equal(t, wantParams, count(`SELECT count(*) FROM `+pgx.Identifier{schema, "config_params"}.Sanitize()),
			round+": seeded config_params")
	}

	upAll("first")
	for i := len(migs) - 1; i >= 0; i-- {
		mg := migs[i]
		down("down "+mg.name, mg.down)
		up("re-up "+mg.name, mg.up) // the down left nothing that blocks the up
		down("down again "+mg.name, mg.down)
	}
	require.Zero(t, objects(schema), "down migrations left objects in the schema")
	upAll("second")
	require.Equal(t, publicBefore, fingerprint(), "a migration resolved a name in the shared public schema")
}

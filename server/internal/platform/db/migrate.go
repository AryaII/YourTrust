package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file" // file:// source
	_ "github.com/jackc/pgx/v5/stdlib"                   // database/sql driver "pgx"
)

// MigrationsSchema holds golang-migrate's bookkeeping table, so that `public` contains exactly the 44 contract tables
// (tools/db_test.sh and `make smoke` count the tables in `public`).
const MigrationsSchema = "yt_migrate"

// Migrate runs `up`, `down` (one step) or `version` against dsn using the files in dir (db/migrations).
func Migrate(ctx context.Context, dsn, dir, cmd string) (string, error) {
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return "", err
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+MigrationsSchema); err != nil {
		return "", fmt.Errorf("create schema %s: %w", MigrationsSchema, err)
	}
	drv, err := pgxmigrate.WithInstance(sqlDB, &pgxmigrate.Config{
		MigrationsTable:       fmt.Sprintf("%q.%q", MigrationsSchema, "schema_migrations"),
		MigrationsTableQuoted: true,
	})
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	m, err := migrate.NewWithDatabaseInstance("file://"+filepath.ToSlash(abs), "pgx5", drv)
	if err != nil {
		return "", err
	}
	switch cmd {
	case "up":
		err = m.Up()
	case "down":
		err = m.Steps(-1)
	case "version":
	default:
		return "", fmt.Errorf("unknown migrate command %q (up|down|version)", cmd)
	}
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return "", err
	}
	v, dirty, verr := m.Version()
	if errors.Is(verr, migrate.ErrNilVersion) {
		return "version: none", nil
	}
	if verr != nil {
		return "", verr
	}
	return fmt.Sprintf("version: %d dirty: %t", v, dirty), nil
}

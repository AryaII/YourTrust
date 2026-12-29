//go:build integration

// Package testenv gives integration tests their infrastructure (docs/conventions.md §11, §13).
//
// It reads YT_TEST_PG_DSN and YT_TEST_REDIS_ADDR (with YT_REDIS_USERNAME / YT_REDIS_PASSWORD / YT_NS of the
// namespace) when they are set — the agent sandbox — and migrates the database up once per test process.
// When they are not set the test is skipped: the Testcontainers fallback needs github.com/testcontainers/testcontainers-go,
// which cannot be resolved from the offline module cache yet (docs/contract-issues.md CI-039).
// Values of the variables are never printed.
package testenv

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

var (
	migrateOnce sync.Once
	migrateErr  error
)

// PG returns a pool on the test database, migrated up. The pool is closed when the test ends.
func PG(t testing.TB) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("YT_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("YT_TEST_PG_DSN not set; Testcontainers fallback not available offline (CI-039)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	migrateOnce.Do(func() {
		dir, err := migrationsDir()
		if err != nil {
			migrateErr = err
			return
		}
		_, migrateErr = db.Migrate(ctx, dsn, dir, "up")
	})
	if migrateErr != nil {
		t.Fatalf("migrate up: %v", migrateErr)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse YT_TEST_PG_DSN: %v", err)
	}
	cfg.MaxConns = 40
	cfg.ConnConfig.Tracer = db.Tracer{} // the same tracer as db.Open, for Statements and the request log (CI-O-007)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Statements runs fn and returns how many statements it sent to PostgreSQL through a pool of PG (or one opened by
// db.Open), counted as the request log counts db_queries (CI-O-007; what counts: server/internal/platform/db/README.md).
// Only statements run with fn's ctx, or a context derived from it, are counted: pass ctx down, or set it on the
// request with req.WithContext(ctx) when fn drives an HTTP handler (the handler's own request count is not disturbed).
// Use it against N+1: the same call over 1 row and over 50 rows must send the same number of statements.
func Statements(t testing.TB, fn func(ctx context.Context)) int64 {
	t.Helper()
	ctx, st := db.WithStats(context.Background())
	fn(ctx)
	return st.Queries()
}

// Redis returns a client in the test namespace, or nil when YT_TEST_REDIS_ADDR is not set (Redis is optional).
func Redis(t testing.TB) (*goredis.Client, ns.NS) {
	t.Helper()
	addr := os.Getenv("YT_TEST_REDIS_ADDR")
	n := ns.NS(os.Getenv("YT_NS"))
	if addr == "" {
		return nil, n
	}
	c := goredis.NewClient(&goredis.Options{Addr: addr, Username: os.Getenv("YT_REDIS_USERNAME"), Password: os.Getenv("YT_REDIS_PASSWORD")})
	t.Cleanup(func() { _ = c.Close() })
	return c, n
}

// NewUser inserts a user row (kind human or ai) for tests and returns its id. users belongs to the account module;
// tests only need a row to satisfy the foreign keys.
func NewUser(t testing.TB, pool *pgxpool.Pool, kind string) string {
	t.Helper()
	id := ids.NewULID()
	var email any
	if kind != "ai" {
		email = "t" + id[len(id)-12:] + "@test.local"
	}
	nick := "t_" + id[len(id)-16:]
	_, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, nickname, email, kind) VALUES ($1, $2, lower($3::text), $4)`, id, nick, email, kind)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return id
}

// Claim is the test view of a claim row.
type Claim struct {
	ID, Title, Domain string
	Folded            bool
}

// NewClaim inserts a claim row created by creatorID (status folded when folded is true) and returns it. claims
// belongs to the claim module; tests only need a row to satisfy the foreign keys.
func NewClaim(t testing.TB, pool *pgxpool.Pool, creatorID string, folded bool) Claim {
	t.Helper()
	c := Claim{ID: ids.NewULID(), Domain: "health", Folded: folded}
	c.Title = "测试说法 " + c.ID[len(c.ID)-8:]
	status := "normal"
	if folded {
		status = "folded"
	}
	_, err := pool.Exec(context.Background(),
		`INSERT INTO claims (id, title, domain, creator_id, status) VALUES ($1, $2, $3::yt_domain, $4, $5)`,
		c.ID, c.Title, c.Domain, creatorID, status)
	if err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	return c
}

// NewEvidence inserts an active evidence row by authorID on a new claim (created by authorID) and returns its id.
// evidences belongs to the claim module; tests only need a row to satisfy the foreign keys (tips, FR-CL-6).
func NewEvidence(t testing.TB, pool *pgxpool.Pool, authorID string) string {
	t.Helper()
	c := NewClaim(t, pool, authorID, false)
	id := ids.NewULID()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url) VALUES ($1, $2, $3, 'support', $4, $5)`,
		id, c.ID, authorID, "测试证据 "+id[len(id)-8:], "https://example.org/e/"+id)
	if err != nil {
		t.Fatalf("insert evidence: %v", err)
	}
	return id
}

func migrationsDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		cand := filepath.Join(dir, "db", "migrations")
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", os.ErrNotExist
		}
		dir = parent
	}
}

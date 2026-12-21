//go:build integration

package main

import (
	"context"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// dbCounter counts pool acquisitions and queries; redisCounter counts Redis commands. A guest request to a login-only
// route must cause none of either: the gate answers before any handler, idempotency or cache work.
type dbCounter struct{ acquires, queries atomic.Int64 }

func (c *dbCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.queries.Add(1)
	return ctx
}
func (c *dbCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (c *dbCounter) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	c.acquires.Add(1)
	return ctx
}
func (c *dbCounter) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

type redisCounter struct{ cmds atomic.Int64 }

func (c *redisCounter) DialHook(next goredis.DialHook) goredis.DialHook { return next }
func (c *redisCounter) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		if cmd.Name() != "hello" && cmd.Name() != "client" { // connection handshake, not a request command
			c.cmds.Add(1)
		}
		return next(ctx, cmd)
	}
}
func (c *redisCounter) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		c.cmds.Add(int64(len(cmds)))
		return next(ctx, cmds)
	}
}

// TestFR_AC_8_E14_GuestGateTouchesNothing_Integration runs the matrix on the production wiring with PostgreSQL and
// Redis: a guest request (with an Idempotency-Key and a body) to a login-only route answers 401 LOGIN_REQUIRED with
// zero pool acquisitions, zero queries and zero Redis commands, so no idempotency key, outbox row or cache entry can
// be written (E14: "不绑定、不创建"). The same route with a valid token from the account issuer passes the gate; with a
// revoked token it answers 401 UNAUTHENTICATED. Guest-callable routes answer without LOGIN_REQUIRED and without 5xx.
func TestFR_AC_8_E14_GuestGateTouchesNothing_Integration(t *testing.T) {
	testenv.PG(t) // skips without YT_TEST_PG_DSN, migrates up once
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	dbc := &dbCounter{}
	pcfg.ConnConfig.Tracer = dbc
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	rc := &redisCounter{}
	if rdb != nil {
		rdb.AddHook(rc)
	} else {
		t.Log("YT_TEST_REDIS_ADDR not set: the zero-Redis-commands and revoked-token checks are skipped")
	}

	c := loadContract(t)
	clk := clock.Real{}
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	e := newEngine(cfg, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	revoked := &account.Revocations{Redis: rdb, NS: n}

	for _, r := range mountedRoutes(t, e, c) {
		path := concretePath(r.Path)
		if r.Op.Guest {
			w, eb := call(e, r.Method, path, "")
			require.NotEqual(t, "LOGIN_REQUIRED", eb.Code, "%s", r)
			require.Less(t, w.Code, 500, "%s: guest call failed with %d %s", r, w.Code, eb.Code)
			continue
		}

		dbc.acquires.Store(0)
		dbc.queries.Store(0)
		rc.cmds.Store(0)
		w, eb := call(e, r.Method, path, "")
		require.Equal(t, http.StatusUnauthorized, w.Code, "%s", r)
		if r.Admin() { // the admin client goes to its own login page (auth.Admin, CI-044)
			require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s", r)
		} else {
			require.Equal(t, "LOGIN_REQUIRED", eb.Code, "%s", r)
		}
		checkErrorBody(t, c, r, w)
		require.Zero(t, dbc.acquires.Load(), "%s: a guest request acquired a database connection", r)
		require.Zero(t, dbc.queries.Load(), "%s: a guest request ran a query", r)
		require.Zero(t, rc.cmds.Load(), "%s: a guest request sent a Redis command", r)

		user := testenv.NewUser(t, pool, "human")
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		w, eb = call(e, r.Method, path, "Bearer "+pair.Access)
		if r.Admin() { // a logged-in non-admin on the admin API → 403; admin tokens come with M7
			require.Equal(t, http.StatusForbidden, w.Code, "%s: a user token on the admin gate", r)
			require.Equal(t, "FORBIDDEN", eb.Code, "%s: a user token on the admin gate", r)
			continue
		}
		require.NotEqual(t, http.StatusUnauthorized, w.Code, "%s: a valid token was refused (%s)", r, eb.Code)
		require.Less(t, w.Code, 500, "%s: valid token, %d %s", r, w.Code, eb.Code)

		if rdb != nil {
			pair, err = tok.Issue(user, "human", 0, time.Hour)
			require.NoError(t, err)
			info, err := tok.ParseAccess(pair.Access)
			require.NoError(t, err)
			require.NoError(t, revoked.Revoke(ctx, info.JTI, clk.Now(), info.Exp))
			w, eb = call(e, r.Method, path, "Bearer "+pair.Access)
			require.Equal(t, http.StatusUnauthorized, w.Code, "%s: revoked token", r)
			require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s: revoked token", r)
		}
	}
}

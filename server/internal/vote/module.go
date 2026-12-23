package vote

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the vote module needs; cmd/api builds them.
type Deps struct {
	Pool   *pgxpool.Pool
	Redis  *goredis.Client // optional: in-flight idempotency marks (the SETNX pre-check of E33)
	NS     ns.NS
	Clock  clock.Clock
	Gates  auth.Gates // castVote, removeLike: Active (a banned account gets 403 ACCOUNT_BANNED)
	Log    *slog.Logger
	Claims Claims      // claim.Directory in production, adapted in cmd/api
	Pages  ClaimPages  // claim.PageCache in production, adapted in cmd/api; nil = no claim-page cache to drop
	Limit  RateLimiter // castVote: ratelimit.vote_per_user_per_minute per user (NFR-SEC); nil = no limit (module tests)
}

// NewService builds the vote service from deps.
func NewService(d Deps) *Service {
	return &Service{Clock: d.Clock, Claims: d.Claims, Out: outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock}}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	pages := d.Pages
	if pages == nil {
		pages = noPages{}
	}
	h := &handlers{
		svc:   NewService(d),
		pool:  d.Pool,
		idem:  &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		pages: pages,
		limit: d.Limit,
		param: params.New(d.Pool, d.Clock),
	}
	return httpx.Module{Name: "vote", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

// noPages is ClaimPages when no claim-page cache is wired (module tests without one).
type noPages struct{}

func (noPages) Forget(context.Context, string) {}

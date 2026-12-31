package claim

import (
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

// Deps are the handles the claim module needs; cmd/api builds them.
type Deps struct {
	Pool   *pgxpool.Pool
	Redis  *goredis.Client // optional: idempotency marks, rate limits, the hot-list ZSET (fallbacks when nil or down)
	NS     ns.NS
	Clock  clock.Clock
	Gates  auth.Gates // writes: Active (a banned account gets 403 ACCOUNT_BANNED, CI-B-001); guest reads: Optional
	Log    *slog.Logger
	Users  UserDirectory // account.Directory in production
	Votes  Votes         // vote.Reader in production, adapted in cmd/api (getClaim)
	Search Searcher      // optional primary searcher (ESSearcher, NFR-ES); PostgreSQL is always the fallback (E36)
	// Materials verifies evidence materials; nil = NoMaterials (no object store configured: materials refused).
	Materials MaterialVerifier
	// Uploads signs material uploads (presignUpload); nil = no object store configured (503).
	Uploads Uploader
	// Tips gives Evidence.tips_total (ledger.TipTotals through cmd/api); nil = NoTips (every total 0).
	Tips Tips
	// Reviews opens a review panel after new evidence (C1, module review through cmd/api); nil = NoReviews.
	Reviews ReviewEntry
	// Bounties checks a bounty favourite's target (FR-CL-7, module bounty through cmd/api); nil = NoBounties.
	Bounties BountyChecker
}

// NewService builds the claim service from deps.
func NewService(d Deps) *Service {
	return &Service{
		Pool: d.Pool, Votes: d.Votes, Params: params.New(d.Pool, d.Clock), Clock: d.Clock, Log: d.Log, Users: d.Users,
		Out: outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock},
		Search: FallbackSearcher{Primary: d.Search, Fallback: PGSearcher{Pool: d.Pool}, Log: d.Log,
			Breaker: &Breaker{Clock: d.Clock}, Gate: NewFallbackGate(MaxFallbackSearches)},
		Materials: materials(d.Materials),
		Uploads:   d.Uploads,
		Tips:      tips(d.Tips),
		Reviews:   reviews(d.Reviews),
		Bounties:  bounties(d.Bounties),
		Redis:     d.Redis,
		NS:        d.NS,
	}
}

func tips(t Tips) Tips {
	if t == nil {
		return NoTips{}
	}
	return t
}

func reviews(r ReviewEntry) ReviewEntry {
	if r == nil {
		return NoReviews{}
	}
	return r
}

func materials(m MaterialVerifier) MaterialVerifier {
	if m == nil {
		return NoMaterials{}
	}
	return m
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module { return module(d, NewService(d)) }

// module is Module with a service built by the caller (tests change its searcher).
func module(d Deps, svc *Service) httpx.Module {
	h := &handlers{
		svc:      svc,
		idem:     &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		accounts: d.Gates.Accounts,
		limit:    &Limiter{Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		rdb:      d.Redis,
		ns:       d.NS,
	}
	return httpx.Module{Name: "claim", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

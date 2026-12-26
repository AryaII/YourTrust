package review

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the review module needs; cmd/api and cmd/worker build them.
type Deps struct {
	Pool      *pgxpool.Pool
	Redis     *goredis.Client // optional: in-flight idempotency marks
	NS        ns.NS
	Clock     clock.Clock
	Gates     auth.Gates // voteReview: Active; listAssignedReviews: Required
	Log       *slog.Logger
	Pages     ClaimPages // claim.PageCache; nil = no claim-page cache to drop
	Summaries Summaries  // listAssignedReviews; required when the routes are mounted
	// Rand draws uniformly from [0, 1) for the weighted reviewer draw; nil = math/rand/v2 (tests pass a fixed source).
	Rand func() float64
}

// NewService builds the review service from deps. cmd/api passes the same service to module claim as its
// ReviewEntry (C1 after new evidence) and the worker uses it for the review entry scan.
func NewService(d Deps) *Service {
	pages := d.Pages
	if pages == nil {
		pages = noPages{}
	}
	out := outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock}
	return &Service{
		Pool: d.Pool, Params: params.New(d.Pool, d.Clock), Clock: d.Clock, Log: d.Log, Pages: pages,
		Out: out, Claims: claim.Verdicts{Out: out}, Rand: d.Rand,
	}
}

// Module returns the registration of this module; cmd/api mounts it. svc is the service from NewService(d).
func Module(d Deps, svc *Service) httpx.Module {
	h := &handlers{
		svc:  svc,
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		sums: d.Summaries,
	}
	return httpx.Module{Name: "review", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

// noPages is ClaimPages when no claim-page cache is wired.
type noPages struct{}

func (noPages) Forget(context.Context, string) {}

package lookup

import (
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the lookup module needs; cmd/api builds them.
type Deps struct {
	Pool   *pgxpool.Pool   // config_params (through platform/params)
	Redis  *goredis.Client // optional: cache of the bindings of a URL (yt:lookup:<url_hash>)
	NS     ns.NS
	Clock  clock.Clock
	Gates  auth.Gates // lookupClaims: Optional (guests may look up, FR-AC-8)
	Log    *slog.Logger
	Claims Claims // claim.LookupReader in production (module claim owns claims and claim_sources)
	// Config overrides the config_params source (tests); nil = ParamsConfig on Pool.
	Config ConfigSource
	// Timeout bounds one lookup (E13) and the candidate read of judgeSameClaim; 0 = DefaultTimeout.
	Timeout time.Duration
	// Judge asks ai-service for judgeSameClaim (FR-PL-6); AIJudge in production. nil = AI not configured: every
	// judgement answers result=unavailable without a call (E15).
	Judge Judge
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	cfg := d.Config
	if cfg == nil {
		cfg = ParamsConfig{Params: params.New(d.Pool, d.Clock)}
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	h := &handlers{
		svc: &Service{Claims: d.Claims, Redis: d.Redis, NS: d.NS, Log: d.Log, SimilarGate: NewSimilarGate(MaxSimilarQueries)},
		cfg: cfg, timeout: timeout,
		judge: d.Judge,
	}
	if h.judge == nil {
		h.judge = AIJudge{} // no URL, no token: unavailable without a call
	}
	return httpx.Module{Name: "lookup", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

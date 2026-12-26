package bounty

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the bounty module needs; cmd/api builds them.
type Deps struct {
	Pool      *pgxpool.Pool
	Redis     *goredis.Client // optional: in-flight idempotency marks
	NS        ns.NS
	Clock     clock.Clock
	Gates     auth.Gates // Required on reads, Active (ban check) on writes
	Log       *slog.Logger
	Directory Directory
	Materials Materials // submission materials (CI-C-005 (1)); nil means NoMaterials: every material is refused
	// Arbitrations gives getBounty the arbitration id of a bounty (FR-AR-1); nil means arbitration_id stays null.
	Arbitrations Arbitrations
}

// NewService builds the bounty service from deps.
func NewService(d Deps) *Service {
	// envelope.producer is "server" for the API and the worker's scans alike: events/topics.yaml lists only server
	// as a producer of bounty.events (docs/contract-issues.md CI-A-004 (1)).
	mats := d.Materials
	if mats == nil {
		mats = NoMaterials{}
	}
	return &Service{
		Materials: mats, Log: d.Log, Poster: ledger.NewPoster(d.Clock, outbox.ProducerServer), Params: params.New(d.Pool, d.Clock), Clock: d.Clock,
		Out: outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock}, Dir: d.Directory, Arbs: d.Arbitrations,
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{
		svc:  NewService(d),
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		pool: d.Pool,
	}
	return httpx.Module{Name: "bounty", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

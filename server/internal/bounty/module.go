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
	// Producer is envelope.producer of the outbox rows this service writes: outbox.ProducerServer (the default) for
	// the API, outbox.ProducerWorker for the timeout scans in cmd/worker.
	Producer string
}

// NewService builds the bounty service from deps.
func NewService(d Deps) *Service {
	producer := d.Producer
	if producer == "" {
		producer = outbox.ProducerServer
	}
	return &Service{
		Poster: ledger.NewPoster(d.Clock, producer), Params: params.New(d.Pool, d.Clock), Clock: d.Clock,
		Out: outbox.Writer{Producer: producer, Clock: d.Clock}, Dir: d.Directory,
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{
		svc:  NewService(d),
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
	}
	return httpx.Module{Name: "bounty", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

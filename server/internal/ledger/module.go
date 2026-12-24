package ledger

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

// Deps are the handles the ledger module needs; cmd/api builds them.
type Deps struct {
	Pool          *pgxpool.Pool
	Redis         *goredis.Client // optional: in-flight idempotency marks, JWT revocation
	NS            ns.NS
	Clock         clock.Clock
	Gates         auth.Gates // Required on reads, Active (ban check) on writes
	Log           *slog.Logger
	GatewaySecret []byte
	PayURL        string
	MockGateway   bool      // serve the mock payment page (config.MockGateway: YT_ENV dev or ci only, fail closed)
	Evidences     Evidences // tipEvidence: author of an evidence (module claim's table; cmd/api passes the adapter)
}

// NewService builds the top-up/wallet service from deps (also used by the worker's timeout scan).
func NewService(d Deps) *Service {
	return &Service{
		Pool: d.Pool, Poster: NewPoster(d.Clock, outbox.ProducerServer), Params: params.New(d.Pool, d.Clock),
		Clock: d.Clock, Out: outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock},
		GatewaySecret: d.GatewaySecret, PayURL: d.PayURL, Evidences: d.Evidences,
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{
		svc:  NewService(d),
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
	}
	return httpx.Module{Name: "ledger", Register: func(r *httpx.Routes) {
		h.routes(r, d.Gates)
		if d.MockGateway {
			(&mockGateway{svc: h.svc, log: d.Log}).routes(r.Root)
		}
	}}
}

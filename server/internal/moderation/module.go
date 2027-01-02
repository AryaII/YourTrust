package moderation

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the moderation module needs; cmd/api builds them.
type Deps struct {
	Pool    *pgxpool.Pool
	Redis   *goredis.Client // idempotency accelerator; may be nil
	NS      ns.NS
	Clock   clock.Clock
	Gates   auth.Gates
	Log     *slog.Logger
	Targets Targets // who a report target is about; nil = NoTargets
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	t := d.Targets
	if t == nil {
		t = NoTargets{}
	}
	h := &handlers{
		svc:  &Service{Pool: d.Pool, Clock: d.Clock, Params: params.New(d.Pool, d.Clock), Targets: t},
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
	}
	return httpx.Module{Name: "moderation", Register: func(r *httpx.Routes) {
		r.API.POST("/reports", d.Gates.Active(), h.createReport)        // FR-MD-1; banned → 403 ACCOUNT_BANNED
		r.API.GET("/tickets/mine", d.Gates.Required(), h.listMyTickets) // FR-MD-3, FR-MD-6; a banned user may read
	}}
}

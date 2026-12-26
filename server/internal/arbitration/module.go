package arbitration

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Deps are the handles the arbitration module needs; cmd/api builds them.
type Deps struct {
	Pool     *pgxpool.Pool
	Redis    *goredis.Client // optional: in-flight idempotency marks
	NS       ns.NS
	Clock    clock.Clock
	Gates    auth.Gates // Required on reads, Active (ban check) on writes
	Log      *slog.Logger
	Bounties Bounties // module bounty's ArbitrationSide, adapted in cmd/api
	Users    Users    // nicknames of the arbitrators (module account)
	Tickets  Tickets  // the arbitration_request ticket (module B, CI-A-022); nil means NoTickets
}

// NewService builds the arbitration service from d. envelope.producer is "server" (events/topics.yaml lists only
// the server as a producer of bounty.events).
func NewService(d Deps) *Service {
	return &Service{
		Bounties: d.Bounties, Users: d.Users, Tickets: d.Tickets, Clock: d.Clock,
		Out: outbox.Writer{Producer: outbox.ProducerServer, Clock: d.Clock},
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{
		svc:  NewService(d),
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		pool: d.Pool,
	}
	return httpx.Module{Name: "arbitration", Register: func(r *httpx.Routes) { h.routes(r, d.Gates) }}
}

// maxBody bounds the request body of requestArbitration, which has none (it is only part of the idempotency
// fingerprint).
const maxBody = 16 << 10

type handlers struct {
	svc  *Service
	idem *idempotency.Service
	pool db.Beginner
}

// routes mounts the handlers. The write uses g.Active(): a banned account gets 403 ACCOUNT_BANNED before any
// idempotency or transaction work (CI-B-001). The read needs a login (conventions §7: arbitration is not guest-callable).
func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	r.API.POST("/bounties/:bounty_id/arbitration", g.Active(), h.requestArbitration)
	r.API.GET("/arbitrations/:arbitration_id", g.Required(), h.getArbitration)
}

// requestArbitration: POST /bounties/{bounty_id}/arbitration (x-idempotent), B13 + A1 by the taker, 201
// ArbitrationView. No config_params are read: the transaction uses only its own connection (AGENTS.md §8).
func (h *handlers) requestArbitration(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		v, err := h.svc.Request(ctx, tx, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, v, nil
	})
}

// getArbitration: GET /arbitrations/{arbitration_id}, the parties' and the arbitrators' view. One read-only
// REPEATABLE READ transaction, so the case, its members, rounds and statements and the bounty's parties are one
// snapshot.
func (h *handlers) getArbitration(c *gin.Context) {
	ctx := c.Request.Context()
	p, _ := auth.FromContext(ctx)
	id := c.Param("arbitration_id")
	var v any
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		out, err := h.svc.Get(ctx, tx, p.UserID, id)
		v = out
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
}

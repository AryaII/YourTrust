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
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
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
	Reviews  Reviews  // kind review (FR-RV-8): module B's review.ArbitrationSide, adapted in cmd/internal/adapters
	Users    Users    // nicknames of the arbitrators (module account)
	Claims   Claims   // claim titles for listMyArbitrations (module claim); cmd/api fills it, the worker does not need it
	Tickets  Tickets  // the arbitration_request ticket (module B, CI-A-022); nil means NoTickets
	// Arbitrators gives A2 the eligible arbitrators (module B's tables; cmd/internal/adapters.Arbitrators).
	Arbitrators Arbitrators
	Rand        func() float64 // the A2 draw; nil = math/rand/v2
}

// NewService builds the arbitration service from d. envelope.producer is "server" (events/topics.yaml lists only
// the server as a producer of bounty.events; the worker's A2 scan writes through the same outbox).
func NewService(d Deps) *Service {
	return &Service{
		Bounties: d.Bounties, Reviews: d.Reviews, Users: d.Users, Claims: d.Claims, Tickets: d.Tickets, Arbitrators: d.Arbitrators,
		Params: params.New(d.Pool, d.Clock), Clock: d.Clock, Log: d.Log, Rand: d.Rand,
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

// maxBody bounds the request bodies: requestArbitration has none (it is only part of the idempotency
// fingerprint); a vote is at most 1000 characters of reason, a statement 2000 (even fully \u-escaped, 12 000 bytes).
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
	r.API.POST("/claims/:claim_id/review-arbitration", g.Active(), h.requestReviewArbitration)
	r.API.GET("/arbitrations", g.Required(), h.listMyArbitrations)
	r.API.GET("/arbitrations/:arbitration_id", g.Required(), h.getArbitration)
	r.API.POST("/arbitrations/:arbitration_id/vote", g.Active(), h.voteArbitration)
	r.API.POST("/arbitrations/:arbitration_id/mediation", g.Active(), h.respondMediation)
	r.API.POST("/arbitrations/:arbitration_id/statement", g.Active(), h.submitStatement)
	r.API.POST("/arbitrations/:arbitration_id/recuse", g.Active(), h.recuseArbitrator)
}

// recuseArbitrator: POST /arbitrations/{arbitration_id}/recuse (x-idempotent), A8 by an active arbitrator, 200 Ok.
// The arbitration parameters (the replacement is drawn as in A2) and deciding_hours are read before the transaction
// opens (AGENTS.md §8); a read error is carried and fails only a recusal that would need it.
func (h *handlers) recuseArbitrator(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	cfg, err := h.svc.LoadConfig(c.Request.Context())
	if err != nil {
		cfg = ConfigError(err)
	}
	med, err := h.svc.LoadMediation(c.Request.Context()) // deciding_hours: a recusal in deciding restarts due_at
	if err != nil {
		med = MediationConfigError(err)
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("arbitration_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		reason, err := ParseRecuse(body)
		if err != nil {
			return 0, nil, err
		}
		ok, err := h.svc.Recuse(ctx, tx, p.UserID, id, reason, cfg, med, h.svc.now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, ok, nil
	})
}

// submitStatement: POST /arbitrations/{arbitration_id}/statement (x-idempotent), A3 by a party, 200 ArbitrationView.
// The mediation parameters (the second statement opens round 1) are read before the transaction opens (AGENTS.md §8);
// a read error is carried and fails only that second statement.
func (h *handlers) submitStatement(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	cfg, err := h.svc.LoadMediation(c.Request.Context())
	if err != nil {
		cfg = MediationConfigError(err)
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("arbitration_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		text, err := ParseStatement(body)
		if err != nil {
			return 0, nil, err
		}
		v, err := h.svc.State(ctx, tx, p.UserID, id, text, cfg, h.svc.now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, v, nil
	})
}

// respondMediation: POST /arbitrations/{arbitration_id}/mediation (x-idempotent), A4–A6 by a party, 200
// ArbitrationView. The mediation parameters (a new round, deciding) are read before the transaction opens (AGENTS.md
// §8); a read error is carried, not answered, as only A5 and A6 need them.
func (h *handlers) respondMediation(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	cfg, err := h.svc.LoadMediation(c.Request.Context())
	if err != nil {
		cfg = MediationConfigError(err)
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("arbitration_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		resp, err := ParseMediation(body)
		if err != nil {
			return 0, nil, err
		}
		v, err := h.svc.Mediate(ctx, tx, p.UserID, id, resp, cfg, h.svc.now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, v, nil
	})
}

// voteArbitration: POST /arbitrations/{arbitration_id}/vote (x-idempotent), A7 by an arbitrator, 200 ArbitrationView.
// The body is validated inside the idempotency run, so a replay returns the stored answer. The compensation
// percentages (a closing taker vote pays P-COMPENSATE) are read before the transaction opens (AGENTS.md §8).
func (h *handlers) voteArbitration(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	// A read error is carried, not answered: only a closing taker vote needs the percentages (closeBounty fails then).
	pay, err := h.svc.LoadCompensation(c.Request.Context())
	if err != nil {
		pay = CompensationConfig{err: err}
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("arbitration_id")
	var closedClaim string // kind review closed by this vote (R4/R5 changed the claim)
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		closedClaim = ""
		req, err := ParseVote(body)
		if err != nil {
			return 0, nil, err
		}
		v, err := h.svc.Vote(ctx, tx, p.UserID, id, req, pay, h.svc.now())
		if err != nil {
			return 0, nil, err
		}
		if v.Kind == oapi.ArbitrationViewKindReview && v.Status == oapi.ArbitrationViewStatusClosed && v.ClaimId != nil {
			closedClaim = *v.ClaimId
		}
		return http.StatusOK, v, nil
	})
	h.forgetAfterCommit(c, closedClaim)
}

// forgetAfterCommit drops the cached claim page once the request that changed the claim (C7, C8, C9) has committed:
// only on a 2xx answer, so a rolled-back transaction leaves the cache alone (dropping it would be harmless anyway).
func (h *handlers) forgetAfterCommit(c *gin.Context, claimID string) {
	if claimID == "" || h.svc.Reviews == nil || c.Writer.Status() < 200 || c.Writer.Status() > 299 {
		return
	}
	h.svc.Reviews.Forget(c.Request.Context(), claimID)
}

// requestReviewArbitration: POST /claims/{claim_id}/review-arbitration (x-idempotent), R2 by the dissenter (FR-RV-8),
// 201 ArbitrationView. The request has no body (it is part of the idempotency fingerprint). No config_params are read:
// the transaction uses only its own connection (AGENTS.md §8). The claim page is dropped after the commit (C7).
func (h *handlers) requestReviewArbitration(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("claim_id")
	var paused string
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		v, err := h.svc.RequestReview(ctx, tx, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		paused = id
		return http.StatusCreated, v, nil
	})
	h.forgetAfterCommit(c, paused)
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

// listMyArbitrations: GET /arbitrations?role=arbitrator|party (FR-AC-7, CI-B-025 (1)). The query is checked before
// any database work (400 VALIDATION_FAILED); then one read-only REPEATABLE READ transaction, so total and the page are
// one snapshot.
func (h *handlers) listMyArbitrations(c *gin.Context) {
	ctx := c.Request.Context()
	p, _ := auth.FromContext(ctx)
	f, err := ParseListFilter(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	now := h.svc.now()
	var v any
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		out, err := h.svc.List(ctx, tx, p.UserID, f, now)
		v = out
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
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

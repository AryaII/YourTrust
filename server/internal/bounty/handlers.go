package bounty

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// listBounties: GET /bounties, the bounty hall (guest-callable; the mine filter needs a login). One read-only REPEATABLE READ transaction, so that
// total and items come from one snapshot; the Directory reads run on it too.
func (h *handlers) listBounties(c *gin.Context) {
	f, err := ParseListQuery(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	ctx := c.Request.Context()
	p, _ := auth.FromContext(ctx) // a guest has no principal: viewer ""
	if f.Mine != nil && p.UserID == "" {
		// refused before a pool connection is taken; List checks it again
		httpx.WriteError(c, yterr.ErrLoginRequired)
		return
	}
	var page oapi.BountyPage
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		var err error
		page, err = h.svc.List(ctx, tx, p.UserID, f)
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// getBounty: GET /bounties/{bounty_id}, the detail by viewer (login required: no token → 401 LOGIN_REQUIRED). The
// parameters (DetailConfig) are read before the transaction opens; then one read-only REPEATABLE READ transaction, so the row,
// timeline and submissions are one snapshot and the Directory reads run on it too.
func (h *handlers) getBounty(c *gin.Context) {
	ctx := c.Request.Context()
	p, _ := auth.FromContext(ctx)
	cfg, err := h.svc.DetailConfig(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id := c.Param("bounty_id")
	var d oapi.BountyDetail
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return err
		}
		var err error
		d, err = h.svc.Get(ctx, tx, cfg, p.UserID, id, h.svc.Clock.Now())
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

// maxBody bounds request bodies of this module (acceptance_criteria is at most 500 characters).
// A submission carries up to 10 evidence items (1000-character body, 2048-byte URL, 5 material keys each) and a
// 1000-character note: about 120 KiB at worst with 4-byte UTF-8 and \u escapes, so it gets its own bound.
const (
	maxBody       = 16 << 10
	maxSubmitBody = 256 << 10
)

type handlers struct {
	svc  *Service
	idem *idempotency.Service
	pool *pgxpool.Pool // read transactions of the bounty hall, and pooled reads before a write transaction opens
}

// routes mounts the handlers. Every write uses g.Active(): a banned account gets 403 ACCOUNT_BANNED before any
// idempotency, transaction or money work (CI-B-001, CI-A-002).
func (h *handlers) routes(r *httpx.Routes, g auth.Gates) {
	active := g.Active()
	r.API.GET("/bounties", g.Optional(), h.listBounties)         // guest-callable: FR-AC-8, CI-044
	r.API.GET("/bounties/:bounty_id", g.Required(), h.getBounty) // login required (BountyDetail: guests see cards only)
	r.API.POST("/bounties", active, h.createBounty)
	r.API.POST("/bounties/:bounty_id/cancel", active, h.cancelBounty)
	r.API.POST("/bounties/:bounty_id/take", active, h.takeBounty)
	r.API.POST("/bounties/:bounty_id/submit", active, h.submitBountyEvidence)
	r.API.POST("/bounties/:bounty_id/accept", active, h.acceptBountyResult)
	r.API.POST("/bounties/:bounty_id/reject", active, h.rejectBountyResult)
	r.API.POST("/bounties/:bounty_id/accept-result", active, h.acceptRejection)
	r.API.POST("/bounties/:bounty_id/ratings", active, h.rateBounty)
}

// rateBounty: POST /bounties/{bounty_id}/ratings (x-idempotent), FR-BT-8. The rating window is read before the
// transaction opens (AGENTS.md §8); the body is validated inside the idempotency run, so a replay returns the stored
// 201 and a second rating with another key gets 409.
func (h *handlers) rateBounty(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	window, err := RatingWindow(c.Request.Context(), h.svc.Params)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		in, err := ParseRating(body)
		if err != nil {
			return 0, nil, err
		}
		if err := h.svc.Rate(ctx, tx, window, p.UserID, id, in, h.svc.Clock.Now()); err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, oapi.Ok{Ok: true}, nil
	})
}

// acceptRejection: POST /bounties/{bounty_id}/accept-result (x-idempotent), B12 by the taker. No body and no
// config_params: the transaction uses only its own connection. Whatever body is sent is only part of the idempotency
// fingerprint.
func (h *handlers) acceptRejection(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		r, err := h.svc.AcceptResult(ctx, tx, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
}

// acceptBountyResult: POST /bounties/{bounty_id}/accept (x-idempotent), B10 by the poster. Timing is read before the
// transaction opens (AGENTS.md §8). The operation has no request body; whatever is sent is only part of the
// idempotency fingerprint.
func (h *handlers) acceptBountyResult(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	tm, err := h.svc.TimingConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		r, err := h.svc.Accept(ctx, tx, tm, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
}

// rejectBountyResult: POST /bounties/{bounty_id}/reject (x-idempotent), B11 by the poster. The reason is validated
// inside the idempotency run, so a replay returns the stored result.
func (h *handlers) rejectBountyResult(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	tm, err := h.svc.TimingConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		reason, err := ParseReject(body)
		if err != nil {
			return 0, nil, err
		}
		r, err := h.svc.Reject(ctx, tx, tm, p.UserID, id, reason, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
}

// submitBountyEvidence: POST /bounties/{bounty_id}/submit (x-idempotent), B5. The object store is asked outside any
// transaction (CI-B-032 (a)), in the order of the idempotency README ("Slow work before the transaction"):
//
//  1. key and fingerprint (400), then the submission limit (AGENTS.md §8: before the transaction);
//  2. idempotency.Lookup on the pool: a finished key replays its stored answer and a key bound to another body gets
//     422, both without asking the object store;
//  3. the body (400 E52), then PrepareSubmit: the unlocked checks (404, 403, 409) and the material keys against the
//     object store, holding no pool connection while the store answers;
//  4. idempotency.Run: under the row lock Submit checks the bounty again and writes. Run still decides races: a
//     second first-attempt with the same key that got past step 2 is replayed or refused there. A refusal of step 3
//     is answered from inside Run as well (it costs a short transaction, never an object-store call), so a retry
//     that raced its own first request is replayed, as before CI-B-032.
func (h *handlers) submitBountyEvidence(c *gin.Context) {
	ctx := c.Request.Context()
	body, err := idempotency.ReadBody(c, maxSubmitBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(ctx)
	req, err := idempotency.FromRequest(c, p.UserID, body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	cfg, err := h.svc.SubmitConfig(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if prev, found, err := h.idem.Lookup(ctx, req); err != nil {
		httpx.WriteError(c, err)
		return
	} else if found {
		idempotency.Write(c, prev)
		return
	}
	id := c.Param("bounty_id")
	in, err := ParseSubmit(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	prep, perr := h.svc.PrepareSubmit(ctx, h.pool, cfg, p.UserID, id, in, h.svc.Clock.Now())
	resp, err := h.idem.Run(ctx, req, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if perr != nil {
			// Run decides the refusal too: a retry whose first request committed after our Lookup is replayed
			// (or gets 409 REQUEST_IN_PROGRESS) instead of a final-looking 409; nothing is stored for an error.
			return 0, nil, decideRefusal(perr)
		}
		r, err := h.svc.Submit(ctx, tx, cfg, p.UserID, id, prep, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	idempotency.Write(c, resp)
}

// takeBounty: POST /bounties/{bounty_id}/take (x-idempotent), B2. The E51 limit is read before the transaction opens
// (AGENTS.md §8).
func (h *handlers) takeBounty(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	cfg, err := h.svc.TakeConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		r, err := h.svc.Take(ctx, tx, cfg, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
}

// cancelBounty: POST /bounties/{bounty_id}/cancel (x-idempotent), B4. No body and no config_params: the transaction
// uses only its own connection.
func (h *handlers) cancelBounty(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	id := c.Param("bounty_id")
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		r, err := h.svc.Cancel(ctx, tx, p.UserID, id, h.svc.Clock.Now())
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, r, nil
	})
}

// createBounty: POST /bounties (x-idempotent), B1. The request is validated inside the idempotency run, so a replay
// returns the stored 201 even after the deadline window or the daily count has moved on.
func (h *handlers) createBounty(c *gin.Context) {
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	p, _ := auth.FromContext(c.Request.Context())
	// config_params are read before the transaction opens: inside it, a cache miss would take a second pool
	// connection while this request already holds one.
	cfg, err := h.svc.PublishConfig(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		now := h.svc.Clock.Now()
		in, err := h.svc.ParsePublish(cfg, body, now)
		if err != nil {
			return 0, nil, err
		}
		d, err := h.svc.Publish(ctx, tx, cfg, p.UserID, in, now)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, d, nil
	})
}

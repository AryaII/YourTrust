package telemetry

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Deps are the handles the telemetry module needs; cmd/api builds them.
type Deps struct {
	Producer kafka.Producer // nil = no broker configured (events are dropped as queue_unavailable)
	NS       ns.NS
	Clock    clock.Clock
	Gates    auth.Gates  // postEvents: Optional (guests may report, PRD 12.3)
	Params   ParamReader // telemetry.retain_days (the retention cut of postEvents, CI-D-013)
	Log      *slog.Logger
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	in := &Ingest{Producer: d.Producer, NS: d.NS, Clock: d.Clock, Params: d.Params, Log: d.Log}
	return httpx.Module{Name: "telemetry", Register: func(r *httpx.Routes) {
		// security: [{}, bearerAuth]: guests may report; a token that is sent must be valid (401). Nginx limits by IP.
		r.API.POST("/events", d.Gates.Optional(), func(c *gin.Context) { postEvents(c, in) })
	}}
}

// postEvents is POST /api/v1/events: 202 {accepted, dropped}; 400 only for a body that is not a TelemetryBatch.
func postEvents(c *gin.Context, in *Ingest) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, MaxBody+1))
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "read", Message: "请求体读取失败"}))
		return
	}
	items, err := ParseBatch(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var uid *string
	if p, ok := auth.FromContext(c.Request.Context()); ok && p.UserID != "" {
		id := p.UserID
		uid = &id
	}
	res := in.Accept(c.Request.Context(), items, uid)
	c.JSON(http.StatusAccepted, oapi.TelemetryAccepted{Accepted: res.Accepted, Dropped: res.Dropped})
}

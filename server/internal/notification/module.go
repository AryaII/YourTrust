package notification

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
)

// Deps are the handles the notification module needs; cmd/api builds them.
type Deps struct {
	Pool  *pgxpool.Pool
	Clock clock.Clock
	Gates auth.Gates // listNotifications: Required (a banned user may read); markNotificationsRead: Active
	Log   *slog.Logger
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{svc: &Service{Pool: d.Pool, Clock: d.Clock}}
	return httpx.Module{Name: "notification", Register: func(r *httpx.Routes) {
		r.API.GET("/notifications", d.Gates.Required(), h.list)         // FR-AC-5
		r.API.POST("/notifications/read", d.Gates.Active(), h.markRead) // FR-AC-5; banned → 403 ACCOUNT_BANNED
	}}
}

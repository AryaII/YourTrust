package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// accountUnread adapts module notification's read-only UnreadCount to account.UnreadNotifications
// (UserMe.unread_notifications, FR-AC-5). On the pool: getMe holds no transaction when it calls it.
type accountUnread struct{ pool *pgxpool.Pool }

var _ account.UnreadNotifications = accountUnread{}

func (a accountUnread) UnreadNotifications(ctx context.Context, userID string) (int64, error) {
	return notification.UnreadCount(ctx, a.pool, userID)
}

// accountPending adapts module arbitration's read-only PendingCount to account.PendingArbitrations
// (UserMe.pending_arbitrations, FR-AC-7, CI-B-025 (1)). On the pool with the API clock (the statement deadline).
type accountPending struct {
	pool *pgxpool.Pool
	clk  clock.Clock
}

var _ account.PendingArbitrations = accountPending{}

func (a accountPending) PendingArbitrations(ctx context.Context, userID string) (int, error) {
	n, err := arbitration.PendingCount(ctx, a.pool, userID, a.clk.Now())
	return int(n), err
}

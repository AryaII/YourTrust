package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/notification"
)

// accountUnread adapts module notification's read-only UnreadCount to account.UnreadNotifications
// (UserMe.unread_notifications, FR-AC-5). On the pool: getMe holds no transaction when it calls it.
type accountUnread struct{ pool *pgxpool.Pool }

var _ account.UnreadNotifications = accountUnread{}

func (a accountUnread) UnreadNotifications(ctx context.Context, userID string) (int64, error) {
	return notification.UnreadCount(ctx, a.pool, userID)
}

package main

// Agent B: the three consumer groups that write notifications (FR-AC-5, events/topics.yaml): notifier-claims
// (claim.events), notifier-bounties (bounty.events) and notification-writer (notify.events). Each handler keeps
// processed_events and its notification rows in one transaction; failures retry and then go to <topic>.dlq.
// Registered from init; main.go is not edited.

import (
	"context"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

const topicNotifyEvents = "notify.events"

// notificationTopics is the topic each notifier group reads.
var notificationTopics = map[string]string{
	notification.GroupClaims:   topicClaimEvents,
	notification.GroupBounties: topicBountyEvents,
	notification.GroupWriter:   topicNotifyEvents,
}

func init() {
	for _, g := range []string{notification.GroupClaims, notification.GroupBounties, notification.GroupWriter} {
		register(Job{Name: g, Run: func(ctx context.Context, d Deps) error { return runNotifier(ctx, d, g) }})
	}
}

// newNotificationHandler is the production handler of group: facts through adapters.NotificationFacts.
func newNotificationHandler(d Deps, group string, clk clock.Clock) *notification.Handler {
	return &notification.Handler{Group: group, DB: d.Pool, Facts: adapters.NotificationFacts{}, Clock: clk,
		Log: d.Log.With("job", group)}
}

func runNotifier(ctx context.Context, d Deps, group string) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(notificationTopics[group]), n.Group(group))
	defer func() { _ = f.Close() }()
	h := newNotificationHandler(d, group, clock.Real{})
	c := &kafka.Consumer{Group: group, Fetcher: f, Handle: h.Handle, Log: h.Log, DLQ: d.DLQ}
	return c.Run(ctx)
}

package main

// Agent D (owner decision 2026-12-22, pulled forward from M5): the outbox relay. Registered from init; main.go is not
// edited for new jobs.

import (
	"context"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

func init() {
	register(Job{Name: "outbox-relay", Run: runOutboxRelay})
}

// runOutboxRelay publishes outbox_events rows to Kafka until ctx ends (internal/platform/kafka.Relay).
func runOutboxRelay(ctx context.Context, d Deps) error {
	p := kafka.NewWriter(d.Cfg.KafkaBrokers)
	defer func() { _ = p.Close() }()
	r := &kafka.Relay{Pool: d.Pool, Producer: p, NS: ns.NS(d.Cfg.NS), Log: d.Log.With("job", "outbox-relay")}
	return r.Run(ctx)
}

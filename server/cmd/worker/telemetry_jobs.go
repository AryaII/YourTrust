package main

// Agent D (a3): the telemetry jobs (NFR-EVT, PRD 12.3). Registered from init; main.go is not edited.
//   - telemetry-writer: consumes telemetry.events and inserts batches into telemetry_events (telemetry.Writer);
//   - telemetry-partitions: creates the day partitions ahead of time and drops them after the retention, at start and
//     every hour (telemetry.Partitions).

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/telemetry"
)

const jobTelemetryPartitions = "telemetry-partitions"

func init() {
	register(Job{Name: telemetry.GroupWriter, Run: runTelemetryWriter})
	register(Job{Name: jobTelemetryPartitions, Run: runTelemetryPartitions})
}

// runTelemetryWriter consumes telemetry.events as group telemetry-writer; failures retry and then go to
// telemetry.events.dlq (Deps.DLQ).
func runTelemetryWriter(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(telemetry.Topic), n.Group(telemetry.GroupWriter))
	defer func() { _ = f.Close() }()
	w := &telemetry.Writer{DB: d.Pool, Fetcher: f, DLQ: d.DLQ, Log: d.Log.With("job", telemetry.GroupWriter)}
	return w.Run(ctx)
}

// runTelemetryPartitions runs Ensure now and every telemetry.PartitionEvery. A failed run is logged and retried on
// the next tick; meanwhile events still land (in the default partition) and are moved by the next good run. The
// retention is config_params telemetry.retain_days, read on every run (30 s cache).
func runTelemetryPartitions(ctx context.Context, d Deps) error {
	clk := clock.Real{}
	p := &telemetry.Partitions{Pool: d.Pool, Clock: clk, Params: params.New(d.Pool, clk), Log: d.Log.With("job", jobTelemetryPartitions)}
	return everyTick(ctx, telemetry.PartitionEvery, func() {
		if _, err := p.Ensure(ctx); err != nil && ctx.Err() == nil {
			p.Log.ErrorContext(ctx, "telemetry partitions failed; retried next hour", "err", err.Error())
		}
	})
}

// everyTick runs f now and then every period until ctx ends.
func everyTick(ctx context.Context, period time.Duration, f func()) error {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

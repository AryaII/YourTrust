package main

// Agent D (a3): the telemetry module's dependencies (NFR-EVT). wire passes telemetryDeps to modules.

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/telemetry"
)

// telemetryDeps builds postEvents' dependencies. The Kafka writer is synchronous (acks=all; nothing is buffered
// after Produce returns), so it needs no flush at shutdown and lives as long as the process. Without brokers the
// valid events are dropped as queue_unavailable and the answer is still 202 (PRD 12.1: telemetry never breaks the
// main flow).
func telemetryDeps(cfg config.Config, pool *pgxpool.Pool, nsp ns.NS, clk clock.Clock, gates auth.Gates, log *slog.Logger) telemetry.Deps {
	d := telemetry.Deps{NS: nsp, Clock: clk, Gates: gates, Params: params.New(pool, clk), Log: log}
	if len(cfg.KafkaBrokers) > 0 {
		d.Producer = kafka.NewWriter(cfg.KafkaBrokers)
	}
	return d
}

package main

// Agent B: the hot-score-updater consumer group of events/topics.yaml (NFR-CONS part (b)). Registered from init.

import (
	"context"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
)

func init() {
	register(Job{Name: claim.GroupHotScoreUpdater, Run: runHotScoreUpdater})
}

// runHotScoreUpdater recomputes the touched claim for every participation event of claim.events (claim.HotUpdater),
// so the hot list follows within seconds; the hot-list job still runs every hot.recompute_seconds for the decay and
// as the repair when an event is lost or skipped.
func runHotScoreUpdater(ctx context.Context, d Deps) error {
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	clk := clock.Real{}
	n := ns.NS(d.Cfg.NS)
	log := d.Log.With("job", claim.GroupHotScoreUpdater)
	j := &claim.HotJob{Pool: d.Pool, Redis: rdb, NS: n, Clock: clk, Votes: hotVotes{}, Params: params.New(d.Pool, clk), Log: log}
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicClaimEvents), n.Group(claim.GroupHotScoreUpdater))
	defer func() { _ = f.Close() }()
	c := &kafka.Consumer{Group: claim.GroupHotScoreUpdater, Fetcher: f, Handle: (&claim.HotUpdater{Job: j, Clock: clk, Log: log}).Handle, Log: log,
		DLQ: d.DLQ}
	return c.Run(ctx)
}

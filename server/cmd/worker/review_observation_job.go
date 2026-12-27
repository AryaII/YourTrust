package main

// Agent B: the observation scan (C4, FR-RV-4) and the reputation-settler consumer group of events/topics.yaml
// (docs/state-machines.md §8). Registered from init; main.go is not edited.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// reviewObservationEvery is the period of the scan: a claim becomes final at most a minute after its 48 h.
const reviewObservationEvery = time.Minute

// reviewObservationBatch bounds the claims handled per run (oldest deadline first).
const reviewObservationBatch = 100

// jobReviewObservation is the name of the C4 scan job.
const jobReviewObservation = "review-observation-scan"

func init() {
	register(Job{Name: jobReviewObservation, Run: runReviewObservation})
	register(Job{Name: review.GroupReputationSettler, Run: runReputationSettler})
}

// runReviewObservation runs review.Service.ScanObservation every reviewObservationEvery until ctx ends. A failed run
// is logged and retried on the next tick. Two workers running it at once finalize each claim once (SKIP LOCKED and
// the state check under the lock). The service drops the claim page after each commit.
func runReviewObservation(ctx context.Context, d Deps) error {
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	log := d.Log.With("job", jobReviewObservation)
	svc := review.NewService(review.Deps{
		Pool: d.Pool, Clock: clock.Real{}, Log: log,
		Pages: claim.PageCache{Redis: rdb, NS: ns.NS(d.Cfg.NS), Log: log},
	})
	var cursor claim.ObservationCursor
	for {
		res, err := svc.ScanObservation(ctx, reviewObservationBatch, cursor)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "observation scan failed", "err", err.Error())
			cursor = claim.ObservationCursor{}
		} else if err == nil {
			cursor = res.Next
		}
		if err == nil && res.Finalized > 0 {
			log.InfoContext(ctx, "observation scan", "checked", res.Checked, "finalized", res.Finalized)
		}
		t := time.NewTimer(reviewObservationEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// newReputationSettler is the production handler of the reputation-settler group.
func newReputationSettler(d Deps, clk clock.Clock) *review.Settler {
	log := d.Log.With("job", review.GroupReputationSettler)
	return &review.Settler{Svc: review.NewService(review.Deps{Pool: d.Pool, Clock: clk, Log: log})}
}

// runReputationSettler consumes claim.events as group reputation-settler. The handler keeps processed_events and the
// reputation changes in one transaction; failures retry and then go to claim.events.dlq (Deps.DLQ).
func runReputationSettler(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicClaimEvents), n.Group(review.GroupReputationSettler))
	defer func() { _ = f.Close() }()
	h := newReputationSettler(d, clock.Real{})
	c := &kafka.Consumer{Group: review.GroupReputationSettler, Fetcher: f, Handle: h.Handle, Log: h.Svc.Log, DLQ: d.DLQ}
	return c.Run(ctx)
}

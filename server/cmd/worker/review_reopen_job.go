package main

// Agent B: the reopen scan (C5, C6; FR-RV-5). Registered from init; main.go is not edited.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// reviewReopenEvery is the period of the scan: it catches a reopen the createEvidence request did not make (the
// process died, too few reviewers) and evidence that arrived between the end of an observation and C4.
const reviewReopenEvery = time.Minute

// reviewReopenBatch bounds the claims handled per run (oldest due_at first).
const reviewReopenBatch = 100

// jobReviewReopen is the name of the C5/C6 scan job.
const jobReviewReopen = "review-reopen-scan"

func init() {
	register(Job{Name: jobReviewReopen, Run: runReviewReopen})
}

// runReviewReopen runs review.Service.ScanReopen every reviewReopenEvery until ctx ends. A failed run is logged and
// retried on the next tick. Two workers running it at once open each panel once (the claim lock and the state check).
func runReviewReopen(ctx context.Context, d Deps) error {
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	log := d.Log.With("job", jobReviewReopen)
	svc := review.NewService(review.Deps{
		Pool: d.Pool, Clock: clock.Real{}, Log: log,
		Pages: claim.PageCache{Redis: rdb, NS: ns.NS(d.Cfg.NS), Log: log},
	})
	var cursor claim.ObservationCursor
	for {
		res, err := svc.ScanReopen(ctx, reviewReopenBatch, cursor)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "reopen scan failed", "err", err.Error())
			cursor = claim.ObservationCursor{}
		} else if err == nil {
			cursor = res.Next
		}
		if err == nil && (res.Reopened > 0 || res.FewReviewers > 0) {
			log.InfoContext(ctx, "reopen scan", "checked", res.Checked, "reopened", res.Reopened, "few_reviewers", res.FewReviewers)
		}
		t := time.NewTimer(reviewReopenEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

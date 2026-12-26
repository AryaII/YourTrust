package main

// Agent B: the review entry scan (FR-RV-1, docs/state-machines.md §3 C1). Registered from init; main.go is not edited.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// reviewEntryEvery is the period of the scan. C1 normally runs right after the createEvidence commit; the scan only
// catches an attempt that never ran and claims that waited for eligible reviewers, so a minute is enough.
const reviewEntryEvery = time.Minute

// reviewEntryBatch bounds the claims checked per run (newest evidence first).
const reviewEntryBatch = 100

func init() {
	register(Job{Name: "review-entry-scan", Run: runReviewEntry})
}

// runReviewEntry runs review.Service.Scan every reviewEntryEvery until ctx ends. A failed run is logged and retried on
// the next tick. Two workers running it at once open each panel once (the claim lock decides).
func runReviewEntry(ctx context.Context, d Deps) error {
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	log := d.Log.With("job", "review-entry-scan")
	svc := review.NewService(review.Deps{
		Pool: d.Pool, Clock: clock.Real{}, Log: log,
		Pages: claim.PageCache{Redis: rdb, NS: ns.NS(d.Cfg.NS), Log: log},
	})
	var cursor claim.EntryCursor // where the next run continues; the zero cursor starts from the newest evidence
	for {
		res, err := svc.Scan(ctx, reviewEntryBatch, cursor)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "review entry scan failed", "err", err.Error())
			cursor = claim.EntryCursor{}
		} else if err == nil {
			cursor = res.Next
		}
		if err == nil && (res.Opened > 0 || res.FewReviewers > 0) {
			log.InfoContext(ctx, "review entry scan", "checked", res.Checked, "opened", res.Opened, "few_reviewers", res.FewReviewers)
		}
		t := time.NewTimer(reviewEntryEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

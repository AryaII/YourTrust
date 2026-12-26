package main

// Agent B: the review voting-deadline scan (CI-B-017 (4), note after docs/state-machines.md §3). Registered from
// init; main.go is not edited.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// reviewDeadlineEvery is the period of the scan. The deadline is review.vote_hours (72 h), so a minute late is nothing.
const reviewDeadlineEvery = time.Minute

// reviewDeadlineBatch bounds the panels handled per run (oldest deadline first).
const reviewDeadlineBatch = 100

func init() {
	register(Job{Name: "review-deadline-scan", Run: runReviewDeadline})
}

// runReviewDeadline runs review.Service.ScanDeadlines every reviewDeadlineEvery until ctx ends. A failed run is logged
// and retried on the next tick. Two workers running it at once replace each late reviewer once (the panel lock and
// the deadline check decide). A replacement does not change the claim page, so no cache is dropped.
func runReviewDeadline(ctx context.Context, d Deps) error {
	log := d.Log.With("job", "review-deadline-scan")
	svc := review.NewService(review.Deps{Pool: d.Pool, Clock: clock.Real{}, Log: log})
	var cursor review.DeadlineCursor
	for {
		res, err := svc.ScanDeadlines(ctx, reviewDeadlineBatch, cursor)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "review deadline scan failed", "err", err.Error())
			cursor = review.DeadlineCursor{}
		} else if err == nil {
			cursor = res.Next
		}
		if err == nil && (res.Replaced > 0 || res.FewReviewers > 0) {
			log.InfoContext(ctx, "review deadline scan", "checked", res.Checked, "replaced", res.Replaced,
				"few_reviewers", res.FewReviewers)
		}
		t := time.NewTimer(reviewDeadlineEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

package main

// Agent A: bounty timeout scans. Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// bountyDeadlineScanEvery is how often bounties past their deadline are refunded (B3, B6; FR-BT-4). A bounty is
// refunded at most this long after its deadline; until then the poster may still cancel an open one (CI-045) and
// a submit is refused by its own deadline check (E53).
const bountyDeadlineScanEvery = 30 * time.Second

// bountyScanBatch is the number of candidates per pass; each candidate gets its own short transaction.
const bountyScanBatch = 200

func init() {
	register(Job{Name: "bounty-deadline-scan", Run: runBountyDeadlineScan})
}

func runBountyDeadlineScan(ctx context.Context, d Deps) error {
	svc := bounty.NewService(bounty.Deps{Pool: d.Pool, Clock: clock.Real{}, Producer: outbox.ProducerWorker})
	t := time.NewTicker(bountyDeadlineScanEvery)
	defer t.Stop()
	for {
		n, err := svc.ExpireDeadlines(ctx, d.Pool, bountyScanBatch)
		if err != nil && ctx.Err() == nil {
			d.Log.ErrorContext(ctx, "bounty deadline scan failed", "err", err.Error())
		}
		if n > 0 {
			d.Log.InfoContext(ctx, "bounties refunded after deadline", "count", n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

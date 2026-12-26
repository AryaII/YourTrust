package main

// Agent A: the arbitration scans. Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// arbitrationAssignEvery is how often accepted cases get their three arbitrators (A2, FR-AR-2). A new case waits at
// most this long; a case with fewer than 3 eligible arbitrators is retried (and alerted) on every run.
const arbitrationAssignEvery = time.Minute

// arbitrationScanBatch is the page size of the scan; each case gets its own short transaction.
const arbitrationScanBatch = 100

func init() {
	register(Job{Name: "arbitration-assign-scan", Run: runArbitrationAssign})
}

// arbitrationDeps is module arbitration as the worker composes it: the same adapters as cmd/api.
func arbitrationDeps(d Deps, clk clock.Clock) arbitration.Deps {
	bd := bounty.Deps{Pool: d.Pool, Clock: clk, Log: d.Log}
	return arbitration.Deps{
		Pool: d.Pool, Clock: clk, Log: d.Log,
		Bounties: adapters.ArbitrationBounties{Side: bounty.NewArbitrationSide(bd)}, Users: account.Directory{},
		Tickets: arbitration.NoTickets{}, Arbitrators: adapters.Arbitrators{},
	}
}

// runArbitrationAssign runs arbitration.Service.ScanAssign every arbitrationAssignEvery until ctx ends. A failed run
// is logged and retried on the next tick. Two workers running it at once assign each case once.
func runArbitrationAssign(ctx context.Context, d Deps) error {
	log := d.Log.With("job", "arbitration-assign-scan")
	ad := arbitrationDeps(d, clock.Real{})
	ad.Log = log
	svc := arbitration.NewService(ad)
	t := time.NewTicker(arbitrationAssignEvery)
	defer t.Stop()
	for {
		res, err := svc.ScanAssign(ctx, d.Pool, arbitrationScanBatch)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "arbitration assign scan failed", "err", err.Error())
		}
		if res.Assigned > 0 || res.FewArbitrators > 0 {
			log.InfoContext(ctx, "arbitration assign scan", "checked", res.Checked, "assigned", res.Assigned,
				"few_arbitrators", res.FewArbitrators)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

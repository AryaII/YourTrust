package main

// Agent A: the arbitration scans. Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"log/slog"
	"time"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/review"
)

// arbitrationAssignEvery is how often accepted cases get their three arbitrators (A2, FR-AR-2). A new case waits at
// most this long; a case with fewer than 3 eligible arbitrators is retried (and alerted) on every run.
const arbitrationAssignEvery = time.Minute

// arbitrationScanBatch is the page size of the scan; each case gets its own short transaction.
const arbitrationScanBatch = 100

// arbitrationDueEvery is how often the 48 h deadlines are checked (FR-AR-4: A3d, the deemed acceptance of A4, the
// deciding expiry). A case is handled at most this long after its deadline.
const arbitrationDueEvery = time.Minute

func init() {
	register(Job{Name: "arbitration-assign-scan", Run: runArbitrationAssign})
	register(Job{Name: "arbitration-due-scan", Run: runArbitrationDue})
}

// runArbitrationDue runs arbitration.Service.ScanDue every arbitrationDueEvery until ctx ends. A failed run is logged
// and retried on the next tick. Two workers running it at once handle each case once (SKIP LOCKED, state in WHERE).
func runArbitrationDue(ctx context.Context, d Deps) error {
	log := d.Log.With("job", "arbitration-due-scan")
	ad := arbitrationDeps(d, clock.Real{})
	ad.Log = log
	// R3d (FR-RV-8) restarts a claim's observation: the claim page is dropped after the commit.
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	ad.Reviews = reviewSide(d, clock.Real{}, claim.PageCache{Redis: rdb, NS: ns.NS(d.Cfg.NS), Log: log}, log)
	svc := arbitration.NewService(ad)
	t := time.NewTicker(arbitrationDueEvery)
	defer t.Stop()
	for {
		res, err := svc.ScanDue(ctx, d.Pool, arbitrationScanBatch)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "arbitration due scan failed", "err", err.Error())
		}
		if res.Closed > 0 || res.Replaced > 0 || res.FewArbitrators > 0 {
			log.InfoContext(ctx, "arbitration due scan", "checked", res.Checked, "closed", res.Closed,
				"replaced", res.Replaced, "few_arbitrators", res.FewArbitrators)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// arbitrationDeps is module arbitration as the worker composes it: the same adapters as cmd/api.
func arbitrationDeps(d Deps, clk clock.Clock) arbitration.Deps {
	bd := bounty.Deps{Pool: d.Pool, Clock: clk, Log: d.Log}
	return arbitration.Deps{
		Pool: d.Pool, Clock: clk, Log: d.Log,
		Bounties: adapters.ArbitrationBounties{Side: bounty.NewArbitrationSide(bd)}, Users: account.Directory{},
		Reviews: reviewSide(d, clk, nil, d.Log), Tickets: arbitration.NoTickets{}, Arbitrators: adapters.Arbitrators{},
	}
}

// reviewSide is module B's claim side of review arbitration (FR-RV-8); pages nil = no claim-page cache to drop (the
// A2 scan changes no claim).
func reviewSide(d Deps, clk clock.Clock, pages review.ClaimPages, log *slog.Logger) adapters.Reviews {
	return adapters.Reviews{Side: review.NewArbitrationSide(review.Deps{Pool: d.Pool, Clock: clk, Log: log, Pages: pages})}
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

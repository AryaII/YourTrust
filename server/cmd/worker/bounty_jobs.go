package main

// Agent A: bounty timeout scans. Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// bountyDeadlineScanEvery is how often bounties past their deadline are refunded (B3, B6; FR-BT-4). A bounty is
// refunded at most this long after its deadline; until then the poster may still cancel an open one (CI-045) and
// a submit is refused by its own deadline check (E53).
const bountyDeadlineScanEvery = 30 * time.Second

// bountyAcceptanceScanEvery is how often pending_acceptance bounties past their 48 h due_at are auto-accepted (B10;
// FR-BT-6). Until the scan reaches one, the poster may still accept it (same money result) but no longer reject it.
const bountyAcceptanceScanEvery = 30 * time.Second

// bountyResponseScanEvery is how often rejected bounties past their 48 h due_at are refunded because the taker did not
// reply (B12; FR-BT-7). Until the scan reaches one, the taker may still accept the result (same money result).
const bountyResponseScanEvery = 30 * time.Second

// bountyPrecheckScanEvery is how often ai_precheck bounties that waited longer than bounty.precheck_timeout_minutes
// are moved on without the AI pre-check (B9b; CI-A-013 (3)). A late result after that is ignored.
const bountyPrecheckScanEvery = 30 * time.Second

// bountyScanBatch is the number of candidates per pass; each candidate gets its own short transaction.
const bountyScanBatch = 200

func init() {
	register(Job{Name: "bounty-deadline-scan", Run: func(ctx context.Context, d Deps) error {
		return runBountyScan(ctx, d, bountyDeadlineScanEvery, "bounty deadline scan", "bounties refunded after deadline",
			func(ctx context.Context, svc *bounty.Service) (int, error) {
				return svc.ExpireDeadlines(ctx, d.Pool, bountyScanBatch)
			})
	}})
	register(Job{Name: "bounty-acceptance-scan", Run: func(ctx context.Context, d Deps) error {
		return runBountyScan(ctx, d, bountyAcceptanceScanEvery, "bounty acceptance scan", "bounties auto-accepted",
			func(ctx context.Context, svc *bounty.Service) (int, error) {
				return svc.AutoAccept(ctx, d.Pool, bountyScanBatch)
			})
	}})
	register(Job{Name: "bounty-response-scan", Run: func(ctx context.Context, d Deps) error {
		return runBountyScan(ctx, d, bountyResponseScanEvery, "bounty response scan", "bounties refunded after no reply",
			func(ctx context.Context, svc *bounty.Service) (int, error) {
				return svc.AutoAcceptResult(ctx, d.Pool, bountyScanBatch)
			})
	}})
	register(Job{Name: "bounty-precheck-timeout-scan", Run: func(ctx context.Context, d Deps) error {
		return runBountyScan(ctx, d, bountyPrecheckScanEvery, "bounty precheck timeout scan", "bounties past the precheck timeout",
			func(ctx context.Context, svc *bounty.Service) (int, error) {
				return svc.ExpirePrechecks(ctx, d.Pool, bountyScanBatch)
			})
	}})
}

// runBountyScan runs scan every period until ctx ends. A failed run is logged and retried on the next tick.
func runBountyScan(ctx context.Context, d Deps, every time.Duration, name, movedMsg string,
	scan func(context.Context, *bounty.Service) (int, error)) error {
	svc := bounty.NewService(bounty.Deps{Pool: d.Pool, Clock: clock.Real{}})
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := scan(ctx, svc)
		if err != nil && ctx.Err() == nil {
			d.Log.ErrorContext(ctx, name+" failed", "err", err.Error())
		}
		if n > 0 {
			d.Log.InfoContext(ctx, movedMsg, "count", n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

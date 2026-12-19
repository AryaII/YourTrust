package main

// Agent A: ledger timeout scans. Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"time"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// topupScanEvery is how often pending top-up orders past their close window are closed (E44). The window itself
// (topup.close_minutes) is a config parameter; this is only the polling period.
const topupScanEvery = 30 * time.Second

func init() {
	register(Job{Name: "topup-close-scan", Run: runTopupCloseScan})
}

func runTopupCloseScan(ctx context.Context, d Deps) error {
	svc := ledger.NewService(ledger.Deps{Pool: d.Pool, Clock: clock.Real{}})
	t := time.NewTicker(topupScanEvery)
	defer t.Stop()
	for {
		n, err := svc.CloseExpiredTopups(ctx, 200)
		switch {
		case err != nil && ctx.Err() == nil:
			d.Log.ErrorContext(ctx, "topup close scan failed", "err", err.Error())
		case n > 0:
			d.Log.InfoContext(ctx, "topup orders closed", "count", n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

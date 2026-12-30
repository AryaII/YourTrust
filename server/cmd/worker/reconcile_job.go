package main

// Agent A: the daily ledger reconciliation (docs/state-machines.md §7, NFR-CONS). Registered from init; main.go is
// not edited for new jobs.

import (
	"context"
	"log/slog"
	"time"

	"github.com/AryaII/yourtrust/server/cmd/worker/reconcile"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// reconcileEvery is the period of the reconciliation ("run daily by reconcile job"); reconcileFirstAfter delays the
// first run after a start so that a restart loop does not run it again and again (a worker restarting more often than
// that never reconciles, which its own restarts already alert on). The run is read-only, so two worker replicas
// running it each is only wasted work, never a wrong result.
const (
	reconcileEvery      = 24 * time.Hour
	reconcileFirstAfter = 5 * time.Minute
	// reconcileLogDiffs caps the diffs written one per log line; the count is always logged.
	reconcileLogDiffs = 100
)

func init() {
	register(Job{Name: "ledger-reconcile", Run: runReconcile})
}

func runReconcile(ctx context.Context, d Deps) error {
	t := time.NewTimer(reconcileFirstAfter)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		rep, err := reconcile.Run(ctx, d.Pool, nil, clock.Real{}.Now())
		if err != nil && ctx.Err() == nil {
			d.Log.ErrorContext(ctx, "ledger reconcile failed", "err", err.Error())
		} else if err == nil {
			metrics.SetReconcileDiff(rep.DiffCount()) // ledger_reconcile_diff (CI-O-010); a failed run keeps the last value
			logReport(ctx, d.Log, rep)
		}
		t.Reset(reconcileEvery)
	}
}

// logReport writes the summary line, and on any difference an ERROR line with alert=true (the alert rule of §7) plus
// one line per diff. Diffs carry ids and point amounts only, never user data. It alerts and freezes nothing until
// FR-AD-6 (docs/state-machines.md §7, CI-A-019 (1)); FR-AD-6 (adminReconcile) builds on this report.
func logReport(ctx context.Context, log *slog.Logger, rep ledger.Report) {
	if rep.DiffCount() == 0 {
		log.InfoContext(ctx, "ledger reconciled", "checked_count", rep.CheckedCount, "diff_count", 0,
			"total_balance_sum", rep.TotalBalanceSum)
		return
	}
	log.ErrorContext(ctx, "ledger reconcile found differences", "alert", true, "checked_count", rep.CheckedCount,
		"diff_count", rep.DiffCount(), "total_balance_sum", rep.TotalBalanceSum)
	for i, df := range rep.Diffs {
		if i == reconcileLogDiffs {
			log.ErrorContext(ctx, "ledger reconcile diffs not logged", "more", rep.DiffCount()-i)
			break
		}
		log.ErrorContext(ctx, "ledger reconcile diff", "kind", df.Kind, "ref", df.Ref, "expected", df.Expected,
			"actual", df.Actual)
	}
}

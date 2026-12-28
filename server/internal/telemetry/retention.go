package telemetry

import (
	"context"
	"fmt"
	"time"
)

const (
	// RetainParam is the config_params key of the detail retention in days (PRD 12.3 明细保留 90 天; migration 0014,
	// CI-D-013 (2)). Partitions of days before today − retain are dropped, and postEvents drops client events older
	// than that.
	RetainParam = "telemetry.retain_days"
	// MaxRetainDays bounds the parameter: a value outside 1..MaxRetainDays is a configuration error, never applied.
	MaxRetainDays = 3650
	// MaxAhead: postEvents drops a client event whose event_time is more than 24 h after now (CI-D-013 (1)); a wrong
	// or forged client clock can no longer park rows in the default partition. Server events are not checked.
	MaxAhead = 24 * time.Hour
)

// ParamReader reads integer config_params values (params.Reader). Read it outside any transaction (AGENTS.md §8).
type ParamReader interface {
	Int(ctx context.Context, key string) (int64, error)
}

// retainDays reads telemetry.retain_days. A missing row or a value outside 1..MaxRetainDays is an error.
func retainDays(ctx context.Context, r ParamReader) (int, error) {
	if r == nil {
		return 0, fmt.Errorf("config_params %q: no reader configured", RetainParam)
	}
	n, err := r.Int(ctx, RetainParam)
	if err != nil {
		return 0, err
	}
	if n < 1 || n > MaxRetainDays {
		return 0, fmt.Errorf("config_params %q = %d: outside 1..%d", RetainParam, n, MaxRetainDays)
	}
	return int(n), nil
}

// retentionCut is the first instant that is kept: the start of the UTC day today − days. Ingest and the partition
// job share it, so an event postEvents accepts is never older than what the next Ensure drops.
func retentionCut(now time.Time, days int) time.Time {
	return utcDay(now).AddDate(0, 0, -days)
}

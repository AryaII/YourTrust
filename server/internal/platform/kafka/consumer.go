package kafka

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Handler applies one message. It must be idempotent (at-least-once delivery): the usual shape is one transaction
// with INSERT INTO processed_events ... ON CONFLICT DO NOTHING plus the effect (events/README.md rule 2). Return
// Permanent(err) for a message that can never succeed; any other error is retried.
type Handler func(ctx context.Context, r Record) error

// Consumer runs a Handler over a Fetcher, one message at a time (so the committed offset is always "everything
// before this is done", no watermark needed).
//
//   - success: commit the offset;
//   - transient error (database down, ...): retry after each of Retry (default RetryDelays: 1 s, 5 s, 30 s), then
//     keep retrying every last delay until it succeeds or ctx ends. The offset is not committed before the handler
//     succeeded, so nothing is lost; the partition waits meanwhile;
//   - Permanent error (a message that can never be applied): logged at ERROR with topic, partition and offset (never
//     the value) and committed, so one bad message does not block its partition. The dead-letter queue that should
//     keep it stays in M5 (owner, 2026-12-22; CI-D-002 (8));
//   - ctx ends: return without committing; the message is delivered again after the restart.
type Consumer struct {
	Group   string // plain group name from events/topics.yaml, for logs
	Fetcher Fetcher
	Handle  Handler
	Log     *slog.Logger
	Retry   []time.Duration
	Sleep   Sleep
}

// Run consumes until ctx ends and returns ctx.Err(). A fetch error other than ctx ending is logged and retried.
func (c *Consumer) Run(ctx context.Context) error {
	for {
		r, err := c.Fetcher.Fetch(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			c.Log.ErrorContext(ctx, "kafka fetch failed", "group", c.Group, "err", err.Error())
			if c.sleep(ctx, time.Second) != nil {
				return ctx.Err()
			}
			continue
		}
		if err := c.Process(ctx, r); err != nil {
			return err
		}
	}
}

// Process handles one record to its end (committed, or ctx ended). It returns only ctx.Err().
func (c *Consumer) Process(ctx context.Context, r Record) error {
	retry := c.Retry
	if len(retry) == 0 {
		retry = RetryDelays
	}
	for attempt := 1; ; attempt++ {
		err := c.Handle(ctx, r)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return c.commit(ctx, r)
		}
		if IsPermanent(err) {
			c.Log.ErrorContext(ctx, "kafka message cannot be applied; skipped", "group", c.Group, "topic", r.Topic,
				"partition", r.Partition, "offset", r.Offset, "err", err.Error())
			return c.commit(ctx, r)
		}
		wait := retry[min(attempt, len(retry))-1]
		c.Log.WarnContext(ctx, "kafka handler failed, will retry", "group", c.Group, "topic", r.Topic,
			"partition", r.Partition, "offset", r.Offset, "attempt", attempt, "next_try", wait.String(), "err", err.Error())
		if c.sleep(ctx, wait) != nil {
			return ctx.Err()
		}
	}
}

// commit stores the offset. A failed commit is logged, not retried: the message will be delivered again and the
// handler is idempotent.
func (c *Consumer) commit(ctx context.Context, r Record) error {
	if err := c.Fetcher.Commit(ctx, r); err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return ctx.Err()
		}
		c.Log.WarnContext(ctx, "kafka commit failed; the message will be redelivered", "group", c.Group, "topic", r.Topic,
			"partition", r.Partition, "offset", r.Offset, "err", err.Error())
	}
	return nil
}

func (c *Consumer) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return RealSleep(ctx, d)
}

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
//   - transient error (database down, ...): retry after each of Retry (default RetryDelays: 1 s, 5 s, 30 s). The
//     offset is not committed before the handler succeeded, so nothing is lost; the partition waits meanwhile;
//   - with DLQ set (NFR-MQ, events/README.md rule 3): a transient error that is still there after the last retry
//     (the 4th run with the default delays), and a Permanent error at once (a message that can never be applied),
//     go to the dead-letter topic: DeadLetter(r) = r.Topic + ".dlq", same key, value and headers, plus x-error,
//     x-attempts and where it came from. It is logged at ERROR (position only, never the value), and the offset is
//     committed only after the dead-letter topic acknowledged it, so nothing is lost. A failed dead-letter publish
//     is retried every last delay without a commit (the partition waits). make dlq-replay puts it back (Replayer);
//   - without DLQ (unit tests, tools): a transient error is retried every last delay until it succeeds, and a
//     Permanent one is logged at ERROR and committed (the behaviour before M5, CI-D-002 (8));
//   - ctx ends: return without committing; the message is delivered again after the restart.
//
// A dead-lettered message no longer blocks its partition, so a later message of the same key can be applied before
// it is replayed. Handlers already must not depend on the order of messages (they read PostgreSQL, rule 4).
type Consumer struct {
	Group   string // plain group name from events/topics.yaml, for logs
	Fetcher Fetcher
	Handle  Handler
	Log     *slog.Logger
	Retry   []time.Duration
	Sleep   Sleep
	DLQ     Producer // dead-letter producer; nil = no dead-lettering (retry forever, log and skip Permanent)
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
		if c.DLQ != nil && (IsPermanent(err) || attempt > len(retry)) {
			return c.deadLetter(ctx, r, attempt, err, retry[len(retry)-1])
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

// shutdownCommitTimeout bounds the one commit made after ctx ended (a dead letter acknowledged during shutdown).
const shutdownCommitTimeout = 5 * time.Second

// deadLetter publishes r to its dead-letter topic, then commits it. A failed publish is retried every wait without a
// commit, until it succeeds or ctx ends.
func (c *Consumer) deadLetter(ctx context.Context, r Record, attempts int, cause error, wait time.Duration) error {
	m := DeadLetter(r, c.Group, attempts, cause)
	for {
		err := c.DLQ.Produce(ctx, []Message{m})[0]
		if err == nil {
			c.Log.ErrorContext(ctx, "kafka message dead-lettered", "group", c.Group, "topic", r.Topic,
				"partition", r.Partition, "offset", r.Offset, "attempts", attempts, "dlq", m.Topic,
				"permanent", IsPermanent(cause), "err", cause.Error())
			if ctx.Err() != nil {
				// Shutdown came while the dead letter was being acknowledged: still store the offset (briefly),
				// or the restarted consumer dead-letters the same message a second time.
				cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownCommitTimeout)
				_ = c.commit(cctx, r)
				cancel()
				return ctx.Err()
			}
			return c.commit(ctx, r)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.Log.ErrorContext(ctx, "kafka dead-letter publish failed; not committed, will retry", "group", c.Group,
			"topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "dlq", m.Topic, "next_try", wait.String(),
			"err", err.Error())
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

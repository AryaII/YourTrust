package kafka

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

// Handler applies one message. It must be idempotent (at-least-once delivery): the usual shape is one transaction
// with INSERT INTO processed_events ... ON CONFLICT DO NOTHING plus the effect (events/README.md rule 2). Return
// Permanent(err) for a message that can never succeed; any other error is retried (Infrastructure says which ones
// are not counted).
type Handler func(ctx context.Context, r Record) error

// Consumer runs a Handler over a Fetcher, one message at a time (so the committed offset is always "everything
// before this is done", no watermark needed). A handler error is one of three kinds (events/README.md rule 3,
// CI-A-017, narrowed by CI-D-006 (3)):
//
//   - success: commit the offset;
//   - infrastructure error (Infrastructure: the dependency cannot be reached at all, e.g. PostgreSQL refuses
//     connections): retried without limit and not counted, after InfraRetryDelays (1 s, 5 s, 30 s, then every
//     30 s). Nothing is committed, so the partition waits and catches up by itself after the outage; nothing is
//     dead-lettered. One WARN line per minute names the group, topic, partition and dependency;
//   - Permanent error: with DLQ set, to the dead-letter topic at once (a message that can never be applied);
//   - any other error counts: retried after each of Retry (default RetryDelays: 1 s, 5 s, 30 s). With DLQ set
//     (NFR-MQ), an error still there after the last retry (the 4th counted run) goes to the dead-letter topic.
//     Infrastructure errors in between neither count nor reset the count.
//
// A dead letter is DeadLetter(r) = r.Topic + ".dlq", same key, value and headers, plus x-error, x-attempts (the
// counted runs) and where it came from. It is logged at ERROR (position only, never the value), and the offset is
// committed only after the dead-letter topic acknowledged it, so nothing is lost. A failed dead-letter publish is
// retried every last delay without a commit (the partition waits). make dlq-replay puts it back (Replayer).
// Without DLQ (unit tests, tools) a counted error is retried every last delay until it succeeds, and a Permanent
// one is logged at ERROR and committed (the behaviour before M5, CI-D-002 (8)). When ctx ends: return without
// committing; the message is delivered again after the restart.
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
	Clock   clock.Clock // paces the infrastructure WARN line; nil = the wall clock
	DLQ     Producer    // dead-letter producer; nil = no dead-lettering (retry forever, log and skip Permanent)
}

// lagTable is the process-wide lag of every (group, topic, partition) this process has fetched from: messages not yet
// committed, as of the last fetch or commit (kafka_consumer_lag). It lives outside Consumer so that a caller building
// a new Consumer per batch still adds up all its partitions. A partition revoked by a rebalance keeps its last value
// until it is fetched again (one worker replica today; docs/conventions.md §8 does not ask for more).
var lagTable = struct {
	sync.Mutex
	m map[lagKey]int64
}{m: map[lagKey]int64{}}

type lagKey struct {
	group, topic string
	partition    int
}

// observeLag records the lag of r's partition and sets kafka_consumer_lag{group,topic} to the sum over the partitions
// of that group and topic. At fetch time the message itself still counts (done=false); after its commit it does not.
// A Record without a high watermark (a fake Fetcher) changes nothing.
func (c *Consumer) observeLag(r Record, done bool) {
	if r.HighWaterMark <= 0 {
		return
	}
	lag := r.HighWaterMark - r.Offset
	if done {
		lag--
	}
	lagTable.Lock()
	defer lagTable.Unlock()
	lagTable.m[lagKey{c.Group, r.Topic, r.Partition}] = max(lag, 0)
	var sum int64
	for k, l := range lagTable.m {
		if k.group == c.Group && k.topic == r.Topic {
			sum += l
		}
	}
	metrics.SetConsumerLag(c.Group, r.Topic, sum)
}

// InfraRetryDelays is the backoff for infrastructure errors (rule 3): 1 s, 5 s, 30 s, then the last one for ever.
var InfraRetryDelays = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}

// infraWarnEvery is how often a consumer that waits on infrastructure logs its WARN line.
const infraWarnEvery = time.Minute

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
	c.observeLag(r, false)
	counted := 0     // runs that ended in an error that counts (Permanent included)
	infraStreak := 0 // infrastructure errors in a row: the backoff step; any other outcome resets it
	var lastWarn time.Time
	for {
		err := c.Handle(ctx, r)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			if !lastWarn.IsZero() {
				c.Log.InfoContext(ctx, "kafka dependency reachable again", "group", c.Group, "topic", r.Topic,
					"partition", r.Partition, "offset", r.Offset)
			}
			return c.commit(ctx, r)
		}
		if dep, ok := Infrastructure(err); ok {
			infraStreak++
			wait := InfraRetryDelays[min(infraStreak, len(InfraRetryDelays))-1]
			if now := c.now(); lastWarn.IsZero() || now.Sub(lastWarn) >= infraWarnEvery {
				lastWarn = now
				c.Log.WarnContext(ctx, "kafka consumer waiting on infrastructure; not counted, will retry",
					"group", c.Group, "topic", r.Topic, "partition", r.Partition, "offset", r.Offset,
					"dependency", dep, "next_try", wait.String(), "err", err.Error())
			}
			if c.sleep(ctx, wait) != nil {
				return ctx.Err()
			}
			continue
		}
		infraStreak = 0
		counted++
		if c.DLQ != nil && (IsPermanent(err) || counted > len(retry)) {
			return c.deadLetter(ctx, r, counted, err, retry[len(retry)-1])
		}
		if IsPermanent(err) {
			c.Log.ErrorContext(ctx, "kafka message cannot be applied; skipped", "group", c.Group, "topic", r.Topic,
				"partition", r.Partition, "offset", r.Offset, "err", err.Error())
			return c.commit(ctx, r)
		}
		wait := retry[min(counted, len(retry))-1]
		c.Log.WarnContext(ctx, "kafka handler failed, will retry", "group", c.Group, "topic", r.Topic,
			"partition", r.Partition, "offset", r.Offset, "attempt", counted, "next_try", wait.String(),
			"err", err.Error())
		if c.sleep(ctx, wait) != nil {
			return ctx.Err()
		}
	}
}

func (c *Consumer) now() time.Time {
	if c.Clock != nil {
		return c.Clock.Now()
	}
	return time.Now()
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
			// Counted once, after the dead-letter topic acknowledged it; a failed publish below is retried, not counted.
			metrics.DeadLetter(c.Group, r.Topic)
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
		return nil
	}
	c.observeLag(r, true)
	return nil
}

func (c *Consumer) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return RealSleep(ctx, d)
}

package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DLQSuffix is the dead-letter topic suffix of events/topics.yaml (defaults.dlq_suffix): a message of topic T that
// its consumer gives up on goes to T + DLQSuffix. T is the full (namespaced) name, so the DLQ is in the same namespace.
const DLQSuffix = ".dlq"

// Headers the consumer adds to a dead-lettered message (events/README.md rule 3 names x-error and x-attempts; the
// others say where it came from). The message's own headers, key and value are copied unchanged.
const (
	HeaderError             = "x-error"
	HeaderAttempts          = "x-attempts"
	HeaderGroup             = "x-group"
	HeaderOriginalTopic     = "x-original-topic"
	HeaderOriginalPartition = "x-original-partition"
	HeaderOriginalOffset    = "x-original-offset"
	// HeaderReplayedFrom is set by Replayer on a message it copied back: "<dlq topic>/<partition>/<offset>".
	HeaderReplayedFrom = "x-replayed-from"
)

// maxErrorHeader caps x-error. Handler errors carry ids and codes, never message bodies (the same text is logged).
const maxErrorHeader = 512

// dlqHeaders are dropped again when a message is replayed, so a replayed message carries exactly the headers it had
// when the relay first sent it (plus x-replayed-from), and a second failure records fresh values.
var dlqHeaders = []string{HeaderError, HeaderAttempts, HeaderGroup, HeaderOriginalTopic, HeaderOriginalPartition,
	HeaderOriginalOffset, HeaderReplayedFrom}

// DeadLetter returns the message that keeps r in its dead-letter topic: same key, value and headers, plus the
// x-* headers above. attempts is how many times the handler ran.
func DeadLetter(r Record, group string, attempts int, cause error) Message {
	h := make(map[string]string, len(r.Headers)+6)
	for k, v := range r.Headers {
		h[k] = v
	}
	msg := "unknown error"
	if cause != nil {
		msg = truncate(cause.Error(), maxErrorHeader)
	}
	h[HeaderError] = msg
	h[HeaderAttempts] = strconv.Itoa(attempts)
	h[HeaderGroup] = group
	h[HeaderOriginalTopic] = r.Topic
	h[HeaderOriginalPartition] = strconv.Itoa(r.Partition)
	h[HeaderOriginalOffset] = strconv.FormatInt(r.Offset, 10)
	return Message{Topic: r.Topic + DLQSuffix, Key: string(r.Key), Value: r.Value, Headers: h}
}

// ReplayMessage returns the message that puts a dead-lettered record r back on its source topic: r.Topic without
// DLQSuffix, same key and value, the original headers (the dead-letter ones removed) and x-replayed-from.
func ReplayMessage(r Record) (Message, error) {
	src, ok := strings.CutSuffix(r.Topic, DLQSuffix)
	if !ok || src == "" {
		return Message{}, fmt.Errorf("kafka: %q is not a dead-letter topic", r.Topic)
	}
	h := make(map[string]string, len(r.Headers)+1)
	for k, v := range r.Headers {
		h[k] = v
	}
	for _, k := range dlqHeaders {
		delete(h, k)
	}
	h[HeaderReplayedFrom] = fmt.Sprintf("%s/%d/%d", r.Topic, r.Partition, r.Offset)
	return Message{Topic: src, Key: string(r.Key), Value: r.Value, Headers: h}, nil
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// DefaultReplayIdle is how long Replayer waits for the next message before it decides the dead-letter topic is
// drained. The first fetch also joins the consumer group, which takes a few seconds on a real broker.
const DefaultReplayIdle = 15 * time.Second

// Replayer copies every message of one dead-letter topic back to its source topic (make dlq-replay), one at a time:
// produce to the source (acks=all), then commit the dead-letter offset. A crash between the two replays that message
// again next time; consumers are idempotent (processed_events, or idempotent writes), so that is safe. Every consumer
// group of the source topic sees the replayed message; the groups that had already applied it skip it.
//
// End bounds one run to the messages that were in the dead-letter topic when it started (partition → end offset,
// EndOffsets): a replayed message that fails again at once (a Permanent one) is dead-lettered again behind End and
// is left for a later run, so a run always ends instead of copying the same message round and round.
type Replayer struct {
	Fetcher  Fetcher  // a group reader of the dead-letter topic
	Producer Producer // writes to the source topic
	Log      *slog.Logger
	Idle     time.Duration // stop after this long without a message (DefaultReplayIdle when 0)
	End      map[int]int64 // replay only offsets below End[partition]; nil = no bound (tests)
}

// Run replays until every partition reached End, or the topic has been idle for Idle, and returns how many messages
// it copied. A produce or commit error stops it (that message is not committed, so the next run copies it again).
// A message at or after End is neither copied nor committed.
func (p *Replayer) Run(ctx context.Context) (int, error) {
	idle := p.Idle
	if idle <= 0 {
		idle = DefaultReplayIdle
	}
	open := map[int]bool{} // partitions with messages left below End
	for part, end := range p.End {
		if end > 0 {
			open[part] = true
		}
	}
	n := 0
	for {
		if p.End != nil && len(open) == 0 {
			return n, nil
		}
		fctx, cancel := context.WithTimeout(ctx, idle)
		r, err := p.Fetcher.Fetch(fctx)
		cancel()
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return n, nil
		}
		if err != nil {
			return n, fmt.Errorf("dlq-replay: fetch: %w", err)
		}
		if p.End != nil {
			end := p.End[r.Partition]
			if r.Offset >= end {
				delete(open, r.Partition) // written after the start: a later run's
				continue
			}
			if r.Offset+1 >= end {
				delete(open, r.Partition)
			}
		}
		m, err := ReplayMessage(r)
		if err != nil {
			return n, err
		}
		if err := p.Producer.Produce(ctx, []Message{m})[0]; err != nil {
			return n, fmt.Errorf("dlq-replay: produce %s/%d/%d to %s: %w", r.Topic, r.Partition, r.Offset, m.Topic, err)
		}
		if err := p.Fetcher.Commit(ctx, r); err != nil {
			return n, fmt.Errorf("dlq-replay: commit %s/%d/%d: %w", r.Topic, r.Partition, r.Offset, err)
		}
		n++
		p.Log.InfoContext(ctx, "dead-lettered message replayed", "from", r.Topic, "partition", r.Partition,
			"offset", r.Offset, "to", m.Topic)
	}
}

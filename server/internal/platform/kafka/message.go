package kafka

import (
	"context"
	"errors"
	"time"
)

// Message is one record to produce. Topic is the full (namespaced) topic name; Key is the partition key.
type Message struct {
	Topic   string
	Key     string
	Value   []byte
	Headers map[string]string
}

// Producer writes messages synchronously. Produce returns one error per message (nil = the broker acknowledged it
// with acks=all), always len(msgs) long. Messages with the same key go to the same partition, in slice order.
type Producer interface {
	Produce(ctx context.Context, msgs []Message) []error
	Close() error
}

// Record is one fetched message. Topic is the full (namespaced) topic name.
type Record struct {
	Topic     string
	Partition int
	Offset    int64
	Key       []byte
	Value     []byte
	Headers   map[string]string
	// HighWaterMark is the partition's end offset (the offset the next message will get) as the broker reported it
	// with this fetch; 0 when the Fetcher does not know it (fakes in tests). Consumer derives kafka_consumer_lag from it.
	HighWaterMark int64
}

// Fetcher reads a consumer group's messages one at a time and commits them by hand (no auto-commit). Commit(r)
// stores "next offset to read" = r.Offset+1 for r's partition.
type Fetcher interface {
	Fetch(ctx context.Context) (Record, error)
	Commit(ctx context.Context, r Record) error
	Close() error
}

// Sleep waits for d or until ctx ends. Tests replace it so they never really sleep.
type Sleep func(ctx context.Context, d time.Duration) error

// RealSleep is the production Sleep.
func RealSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RetryDelays is the consumer backoff of events/topics.yaml and events/README.md rule 3: retry after 1 s, 5 s and
// 30 s, then dead-letter (Consumer.DLQ); a consumer without a DLQ keeps retrying every 30 s instead.
var RetryDelays = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}

// permanentError marks a handler error that retrying cannot fix (a malformed message).
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent wraps err so the consumer does not retry the message (it logs and skips it).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

package kafka

import (
	"context"
	"errors"
	"strings"
	"time"

	kgo "github.com/segmentio/kafka-go"
)

// Batch limits. The relay keeps one call's messages under MaxBatchMessages and MaxBatchBytes, so kafka-go sends
// at most one produce request per partition per call: all messages of one key (one partition) then succeed or fail
// together, and a partial failure can never reorder a key (events/README.md rule 4).
const (
	MaxBatchMessages = 100
	MaxBatchBytes    = 900 << 10 // below kafka-go's and the broker's 1 MiB default, with room for record overhead
	writerBatchBytes = 1 << 20
	writeTimeout     = 10 * time.Second
	writerAttempts   = 3
)

// Writer is the segmentio/kafka-go implementation of Producer: acks=all, murmur2 partitioner (the Java and
// aiokafka default, so Go and Python put one key on the same partition), no topic auto-creation.
type Writer struct{ w *kgo.Writer }

// NewWriter returns a synchronous producer for brokers.
func NewWriter(brokers []string) *Writer {
	return &Writer{w: &kgo.Writer{
		Addr:                   kgo.TCP(brokers...),
		Balancer:               kgo.Murmur2Balancer{},
		RequiredAcks:           kgo.RequireAll,
		BatchSize:              MaxBatchMessages,
		BatchBytes:             writerBatchBytes,
		BatchTimeout:           5 * time.Millisecond,
		WriteTimeout:           writeTimeout,
		ReadTimeout:            writeTimeout,
		MaxAttempts:            writerAttempts,
		AllowAutoTopicCreation: false,
	}}
}

// Produce implements Producer.
func (p *Writer) Produce(ctx context.Context, msgs []Message) []error {
	out := make([]kgo.Message, len(msgs))
	for i, m := range msgs {
		out[i] = kgo.Message{Topic: m.Topic, Key: []byte(m.Key), Value: m.Value, Headers: toHeaders(m.Headers)}
	}
	return perMessage(p.w.WriteMessages(ctx, out...), len(msgs))
}

// Close flushes and closes the writer.
func (p *Writer) Close() error { return p.w.Close() }

// perMessage maps kafka-go's result to one error per message. A WriteErrors value is already per message; any other
// error (no metadata, context ended, message too large) means none of the messages is known to be written.
func perMessage(err error, n int) []error {
	errs := make([]error, n)
	if err == nil {
		return errs
	}
	var we kgo.WriteErrors
	if errors.As(err, &we) && len(we) == n {
		copy(errs, we)
		return errs
	}
	for i := range errs {
		errs[i] = err
	}
	return errs
}

func toHeaders(h map[string]string) []kgo.Header {
	if len(h) == 0 {
		return nil
	}
	out := make([]kgo.Header, 0, len(h))
	for k, v := range h {
		out = append(out, kgo.Header{Key: k, Value: []byte(v)})
	}
	return out
}

// Reader is the segmentio/kafka-go group reader: manual commit (CommitInterval 0 = synchronous commits), and
// a new group starts at the earliest offset, so events relayed before the group first joined are not skipped.
type Reader struct{ r *kgo.Reader }

// NewReader returns a group reader of topic (full name) in group (full name).
func NewReader(brokers []string, topic, group string) *Reader {
	return &Reader{r: kgo.NewReader(kgo.ReaderConfig{
		Brokers:        brokers,
		GroupID:        group,
		Topic:          topic,
		StartOffset:    kgo.FirstOffset,
		CommitInterval: 0,
		MinBytes:       1,
		MaxBytes:       writerBatchBytes,
		MaxWait:        500 * time.Millisecond,
	})}
}

// Fetch implements Fetcher.
func (f *Reader) Fetch(ctx context.Context) (Record, error) {
	m, err := f.r.FetchMessage(ctx)
	if err != nil {
		return Record{}, err
	}
	h := make(map[string]string, len(m.Headers))
	for _, x := range m.Headers {
		h[x.Key] = string(x.Value)
	}
	return Record{Topic: m.Topic, Partition: m.Partition, Offset: m.Offset, Key: m.Key, Value: m.Value, Headers: h,
		HighWaterMark: m.HighWaterMark}, nil
}

// Commit implements Fetcher (kafka-go stores Offset+1).
func (f *Reader) Commit(ctx context.Context, r Record) error {
	return f.r.CommitMessages(ctx, kgo.Message{Topic: r.Topic, Partition: r.Partition, Offset: r.Offset})
}

// Close leaves the group.
func (f *Reader) Close() error { return f.r.Close() }

// EndOffsets returns, per partition of topic, the offset the next message will get (the high watermark).
func EndOffsets(ctx context.Context, brokers []string, topic string) (map[int]int64, error) {
	if len(brokers) == 0 {
		return nil, errors.New("kafka: no brokers")
	}
	conn, err := kgo.DialContext(ctx, "tcp", brokers[0])
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	parts, err := conn.ReadPartitions(topic)
	if err != nil {
		return nil, err
	}
	out := make(map[int]int64, len(parts))
	for _, p := range parts {
		lc, err := kgo.DialLeader(ctx, "tcp", brokers[0], topic, p.ID)
		if err != nil {
			return nil, err
		}
		out[p.ID], err = lc.ReadLastOffset()
		_ = lc.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Brokers splits a comma-separated broker list, dropping blanks.
func Brokers(s string) []string {
	var out []string
	for _, b := range strings.Split(s, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

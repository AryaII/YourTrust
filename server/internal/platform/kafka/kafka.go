// Package kafka will own the segmentio/kafka-go writer and readers (manual offset commit, AGENTS.md §4) used by the
// outbox relay and the consumers. Topic and group names come from events/topics.yaml through platform/ns.
//
// Phase 0 only needs readiness, so this file checks that a broker accepts TCP connections. kafka-go is not a
// dependency yet: its module github.com/klauspost/compress could not be downloaded inside the agent sandbox
// (see docs/contract-issues.md CI-031). Agent A adds kafka-go with the outbox relay.
package kafka

import (
	"context"
	"errors"
	"net"
)

// Ping succeeds when at least one broker accepts a TCP connection.
func Ping(ctx context.Context, brokers []string) error {
	if len(brokers) == 0 {
		return errors.New("no kafka brokers configured")
	}
	var d net.Dialer
	var errs []error
	for _, b := range brokers {
		c, err := d.DialContext(ctx, "tcp", b)
		if err == nil {
			return c.Close()
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

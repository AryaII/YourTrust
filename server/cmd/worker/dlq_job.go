package main

// Agent A (NFR-MQ): the dead-letter side of the Kafka consumers.
//
// Every consumer job sets kafka.Consumer.DLQ = Deps.DLQ (one writer shared by the worker, created in main.go), so a
// message whose handler still fails after the counted retries (1 s, 5 s, 30 s), or can never be applied, is kept in
// <topic>.dlq with x-error and x-attempts instead of blocking its partition (events/README.md rule 3). An outage of
// a dependency (kafka.Infrastructure) is not counted: the consumer waits and catches up by itself, nothing goes to
// the DLQ.
//
// `worker dlq-replay <topic>.dlq` (make dlq-replay TOPIC=...) copies those messages back to <topic> with their key,
// value and original headers, then exits once it reached the end offsets the topic had at the start (or after
// kafka.DefaultReplayIdle without a message). It needs PostgreSQL only because every worker command opens the pool.
// Run it after the cause of a dead letter is fixed (a handler bug, or a dependency that accepted connections and then
// hung: a deadline after the request was sent counts, CI-D-006 (3)).

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// knownTopics are the topics of events/topics.yaml (TestNfrMq_DLQReplayKnowsEveryTopic keeps the two equal).
var knownTopics = []string{"claim.events", "bounty.events", "ledger.events", "ai.tasks", "ai.results", "notify.events",
	"telemetry.events"}

// replayGroupPrefix names the consumer group that reads a dead-letter topic for the replay: <ns>.dlq-replay.<topic>
// (n.Group). Without a namespace (compose) that is the group the removed console script used, so its offsets are
// kept; in a namespace the script's group was dlq-replay.<ns>.<topic>, so the first run there may copy again what the
// script copied (harmless: consumers are idempotent).
const replayGroupPrefix = "dlq-replay."

func init() {
	registerCommand("dlq-replay", runDLQReplay)
}

// replaySource checks the argument of dlq-replay and returns the plain source topic. The argument is a topic of
// events/topics.yaml plus ".dlq", either plain or with this worker's own namespace prefix (ai-service/README.md writes
// <ns>.ai.tasks.dlq); the prefix used is always YT_NS, never one taken from the argument.
func replaySource(n ns.NS, arg string) (string, error) {
	if src, ok := strings.CutSuffix(arg, kafka.DLQSuffix); ok {
		for _, t := range knownTopics {
			if src == t || src == n.Topic(t) {
				return t, nil
			}
		}
	}
	return "", fmt.Errorf("usage: worker dlq-replay <topic>%s, topic one of %s", kafka.DLQSuffix, strings.Join(knownTopics, ", "))
}

func runDLQReplay(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	arg := ""
	if len(os.Args) == 3 {
		arg = os.Args[2]
	}
	src, err := replaySource(n, arg)
	if err != nil {
		return err
	}
	if len(d.Cfg.KafkaBrokers) == 0 {
		return fmt.Errorf("dlq-replay: YT_KAFKA_BROKERS is empty")
	}
	_, err = replayDLQ(ctx, d.Cfg.KafkaBrokers, n, src, 0, d.Log.With("command", "dlq-replay"))
	return err
}

// replayDLQ copies the messages that <ns>.<src>.dlq holds now back to <ns>.<src> (group <ns>.dlq-replay.<src>) and
// returns how many it copied. Messages dead-lettered while it runs are left for the next run (Replayer.End).
func replayDLQ(ctx context.Context, brokers []string, n ns.NS, src string, idle time.Duration, log *slog.Logger) (int, error) {
	dlq := n.Topic(src) + kafka.DLQSuffix
	end, err := kafka.EndOffsets(ctx, brokers, dlq)
	if err != nil {
		return 0, fmt.Errorf("dlq-replay: end offsets of %s: %w", dlq, err)
	}
	f := kafka.NewReader(brokers, dlq, n.Group(replayGroupPrefix+src))
	defer func() { _ = f.Close() }()
	w := kafka.NewWriter(brokers)
	defer func() { _ = w.Close() }()
	log.InfoContext(ctx, "dlq-replay started", "from", dlq, "to", n.Topic(src))
	copied, err := (&kafka.Replayer{Fetcher: f, Producer: w, Log: log, Idle: idle, End: end}).Run(ctx)
	log.InfoContext(ctx, "dlq-replay finished", "from", dlq, "copied", copied)
	return copied, err
}

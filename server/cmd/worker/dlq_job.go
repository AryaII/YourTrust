package main

// Agent A (NFR-MQ): the dead-letter side of the Kafka consumers.
//
// Every consumer job sets kafka.Consumer.DLQ = Deps.DLQ (one writer shared by the worker, created in main.go), so a
// message whose handler still fails after the retries (1 s, 5 s, 30 s), or can never be applied, is kept in
// <topic>.dlq with x-error and x-attempts instead of blocking its partition (events/README.md rule 3).
//
// `worker dlq-replay <topic>.dlq` (make dlq-replay TOPIC=...) copies those messages back to <topic> with their key,
// value and original headers, then exits when the dead-letter topic has been idle for kafka.DefaultReplayIdle.

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// knownTopics are the topics of events/topics.yaml (TestNfrMq_DLQReplayKnowsEveryTopic keeps the two equal).
var knownTopics = []string{"claim.events", "bounty.events", "ledger.events", "ai.tasks", "ai.results", "notify.events",
	"telemetry.events"}

// replayGroupPrefix names the consumer group that reads a dead-letter topic for the replay: dlq-replay.<topic>, the
// same group the interim console script used, so offsets it committed are kept.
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
	dlq := n.Topic(src) + kafka.DLQSuffix
	f := kafka.NewReader(d.Cfg.KafkaBrokers, dlq, n.Group(replayGroupPrefix+src))
	defer func() { _ = f.Close() }()
	w := kafka.NewWriter(d.Cfg.KafkaBrokers)
	defer func() { _ = w.Close() }()
	log := d.Log.With("command", "dlq-replay")
	log.InfoContext(ctx, "dlq-replay started", "from", dlq, "to", n.Topic(src))
	copied, err := (&kafka.Replayer{Fetcher: f, Producer: w, Log: log}).Run(ctx)
	log.InfoContext(ctx, "dlq-replay finished", "from", dlq, "copied", copied)
	return err
}

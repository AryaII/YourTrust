package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// TestNfrEs_IndexerEventFilter: events of claim.events the group does not consume are committed without reading
// anything; a malformed envelope or an indexed event without a claim aggregate is permanent (logged and skipped).
func TestNfrEs_IndexerEventFilter(t *testing.T) {
	h := &esClaimIndexer{Log: logging.NewTo(io.Discard, "worker", "error")} // no DB, no ES: nothing may be read
	ctx := context.Background()
	rec := func(v string) kafka.Record { return kafka.Record{Topic: "claim.events", Value: []byte(v)} }

	for _, et := range []string{"vote.cast", "comment.created", "claim.source_bound", "review.panel_opened"} {
		require.NoError(t, h.Handle(ctx, rec(`{"event_id":"0b9a5a3e-6f43-4c1b-9b1e-0d8f7c6a5b4e","event_type":"`+et+
			`","aggregate_type":"claim","aggregate_id":"01J00000000000000000000000"}`)), et)
	}
	for name, v := range map[string]string{
		"not json":       `{`,
		"no event id":    `{"event_type":"claim.created"}`,
		"bad aggregate":  `{"event_id":"0b9a5a3e-6f43-4c1b-9b1e-0d8f7c6a5b4e","event_type":"claim.created","aggregate_type":"claim","aggregate_id":"x"}`,
		"not a claim":    `{"event_id":"0b9a5a3e-6f43-4c1b-9b1e-0d8f7c6a5b4e","event_type":"claim.folded","aggregate_type":"bounty","aggregate_id":"01J00000000000000000000000"}`,
		"no event type":  `{"event_id":"0b9a5a3e-6f43-4c1b-9b1e-0d8f7c6a5b4e"}`,
		"aggregate null": `{"event_id":"0b9a5a3e-6f43-4c1b-9b1e-0d8f7c6a5b4e","event_type":"evidence.submitted","aggregate_type":"claim"}`,
	} {
		err := h.Handle(ctx, rec(v))
		require.Error(t, err, name)
		require.True(t, kafka.IsPermanent(err), name)
	}
}

// TestNfrEs_IndexedEventsMatchTopics: the events the indexer acts on are exactly the ones events/topics.yaml lists
// for es-indexer-claims.
func TestNfrEs_IndexedEventsMatchTopics(t *testing.T) {
	want := topicGroupEvents(t, topicClaimEvents, groupESIndexerClaims)
	got := make([]string, 0, len(esIndexedEvents))
	for e := range esIndexedEvents {
		got = append(got, e)
	}
	require.ElementsMatch(t, want, got)
}

// topicGroupEvents reads the events one consumer group of one topic consumes from events/topics.yaml.
func topicGroupEvents(t *testing.T, topic, group string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "events", "topics.yaml"))
	require.NoError(t, err)
	var doc struct {
		Topics []struct {
			Name      string `yaml:"name"`
			Consumers []struct {
				Group  string   `yaml:"group"`
				Events []string `yaml:"events"`
			} `yaml:"consumers"`
		} `yaml:"topics"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	for _, tp := range doc.Topics {
		if tp.Name != topic {
			continue
		}
		for _, c := range tp.Consumers {
			if c.Group == group {
				return c.Events
			}
		}
	}
	t.Fatalf("group %s of topic %s not in events/topics.yaml", group, topic)
	return nil
}

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// TestNfrMq_DLQReplayKnowsEveryTopic: dlq-replay accepts exactly <topic>.dlq for the topics of events/topics.yaml,
// plain or with the worker's own YT_NS prefix, and never another namespace's name.
func TestNfrMq_DLQReplayKnowsEveryTopic(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "events", "topics.yaml"))
	require.NoError(t, err)
	var doc struct {
		Defaults struct {
			DLQSuffix string `yaml:"dlq_suffix"`
		} `yaml:"defaults"`
		Topics []struct {
			Name string `yaml:"name"`
		} `yaml:"topics"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	assert.Equal(t, ".dlq", doc.Defaults.DLQSuffix)
	var names []string
	for _, tp := range doc.Topics {
		names = append(names, tp.Name)
		for _, arg := range []string{tp.Name + ".dlq", "a1." + tp.Name + ".dlq"} {
			src, err := replaySource("a1", arg)
			require.NoError(t, err, arg)
			assert.Equal(t, tp.Name, src)
		}
	}
	assert.ElementsMatch(t, names, knownTopics)

	for _, bad := range []string{"", "bounty.events", "a2.bounty.events.dlq", "unknown.dlq", ".dlq", "bounty.events.dlq.dlq"} {
		_, err := replaySource("a1", bad)
		assert.Error(t, err, bad)
	}
	_, err = replaySource("", "a1.bounty.events.dlq")
	assert.Error(t, err, "another namespace's topic, seen from the compose worker")
}

// TestNfrMq_EveryConsumerDeadLetters: every Kafka consumer the worker runs sets DLQ: d.DLQ, so no consumer
// silently skips (or blocks on) a message the contract says goes to <topic>.dlq.
func TestNfrMq_EveryConsumerDeadLetters(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	found := 0
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		require.NoError(t, err)
		ast.Inspect(file, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Consumer" || fmt.Sprint(sel.X) != "kafka" {
				return true
			}
			found++
			dlq := false
			for _, e := range cl.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok && fmt.Sprint(kv.Key) == "DLQ" {
					v, isSel := kv.Value.(*ast.SelectorExpr)
					dlq = isSel && fmt.Sprint(v.X) == "d" && v.Sel.Name == "DLQ"
				}
			}
			assert.True(t, dlq, "%s: a kafka.Consumer without DLQ: d.DLQ", fset.Position(cl.Pos()))
			return true
		})
	}
	assert.GreaterOrEqual(t, found, 4, "ai-task-dispatcher, ai-result-handler, es-indexer-claims, hot-score-updater")
}

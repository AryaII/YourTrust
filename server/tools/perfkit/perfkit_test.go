package perfkit

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNfrPerf_Median(t *testing.T) {
	assert.Equal(t, 2.0, Median([]float64{3, 1, 2}), "odd: the middle value of the sorted values")
	assert.Equal(t, 2.5, Median([]float64{4, 1, 3, 2}), "even: the mean of the two middle values")
	assert.Equal(t, 5.0, Median([]float64{5}))
	assert.Equal(t, 0.0, Median(nil))
	v := []float64{3, 1, 2}
	Median(v)
	assert.Equal(t, []float64{3, 1, 2}, v, "the caller's slice is not sorted in place")
}

func TestNfrPerf_RefusedOutsideDevAndCI(t *testing.T) {
	for _, env := range []string{"dev", "ci"} {
		assert.NoError(t, EnvAllowed("perf-queries", env), env)
	}
	for _, env := range []string{"", "prod", "production", "DEV", "dev ", "staging", "test"} {
		err := EnvAllowed("perf-compare", env)
		require.Error(t, err, "YT_ENV %q", env)
		assert.Contains(t, err.Error(), "refused")
	}
}

func TestNfrPerf_EntryFields(t *testing.T) {
	var b strings.Builder
	require.NoError(t, Entry{Agent: "d-ai", Kind: "query", Topic: "x", Date: time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC),
		Commits: "abc", Machine: "m", Data: "d", Command: "make perf-queries", Runs: "20", Body: "| t |\n"}.Render(&b))
	out := b.String()
	for _, f := range []string{"- agent, PR: d-ai, #NNN", "- kind: query", "- commits: abc", "- machine: m", "- data: d",
		"- command: make perf-queries", "- runs: 20", "- measured: 2026-12-29T08:00:00Z", "| t |", "- not collected: none",
		"- reading: <", "- limits: a sandbox run"} {
		assert.Contains(t, out, f, "the fields of docs/perf/README.md")
	}
	assert.Equal(t, "d-ai", AgentName("a3"))
	assert.Equal(t, "owner", AgentName(""))
	assert.Equal(t, "0.083", Ms(0.0834))
	assert.Equal(t, "3.00", Ms(3))
	assert.Equal(t, "250", Ms(250.4))
}

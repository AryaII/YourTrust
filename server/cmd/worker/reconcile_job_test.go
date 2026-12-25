package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
)

func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &m))
		out = append(out, m)
	}
	return out
}

// TestNfrCons_ReconcileJobLogs: a clean report is one INFO line; a report with differences raises the alert of §7
// (an ERROR line with alert=true and the count) and logs each diff, capped at reconcileLogDiffs.
func TestNfrCons_ReconcileJobLogs(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	logReport(context.Background(), log, ledger.Report{CheckedCount: 3, RanAt: time.Now()})
	lines := logLines(t, &buf)
	require.Len(t, lines, 1)
	assert.Equal(t, "INFO", lines[0]["level"])
	assert.Equal(t, "ledger reconciled", lines[0]["msg"])

	buf.Reset()
	rep := ledger.Report{CheckedCount: 3}
	for i := 0; i < reconcileLogDiffs+5; i++ {
		rep.Add(ledger.Diff{Kind: ledger.DiffAvailable, Ref: "u", Expected: 1, Actual: 2})
	}
	logReport(context.Background(), log, rep)
	lines = logLines(t, &buf)
	require.Len(t, lines, 1+reconcileLogDiffs+1)
	assert.Equal(t, "ERROR", lines[0]["level"])
	assert.Equal(t, true, lines[0]["alert"])
	assert.EqualValues(t, reconcileLogDiffs+5, lines[0]["diff_count"])
	assert.Equal(t, ledger.DiffAvailable, lines[1]["kind"])
	assert.EqualValues(t, 5, lines[len(lines)-1]["more"])
}

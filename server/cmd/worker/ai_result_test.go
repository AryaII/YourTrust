package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// fakeSummaries records what the job applied and answers with res/err.
type fakeSummaries struct {
	completed []claim.SummaryCompleted
	failed    []string // task_id/error_code/retryable
	res       string
	err       error
}

func (f *fakeSummaries) Completed(_ context.Context, p claim.SummaryCompleted) (string, error) {
	f.completed = append(f.completed, p)
	if f.err != nil {
		return "", f.err
	}
	if err := p.Validate(); err != nil {
		return "", err
	}
	return f.res, nil
}

func (f *fakeSummaries) Failed(_ context.Context, taskID, code string, retryable bool) (string, error) {
	r := "false"
	if retryable {
		r = "true"
	}
	f.failed = append(f.failed, taskID+"/"+code+"/"+r)
	return f.res, f.err
}

const (
	resTask  = "01JFQ0000000000000000000T1"
	resClaim = "01JFQ0000000000000000000C1"
	resHash  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	resEnv   = `{"event_id":"0b1c3c58-62c4-4a7e-9a52-0d6c8f4d2b11","event_version":1,`
)

func summaryMsg(extra string) string {
	return resEnv + `"event_type":"ai.summary_completed","aggregate_type":"claim","payload":{"task_id":"` + resTask +
		`","claim_id":"` + resClaim + `","evidence_hash":"` + resHash + `","summary":"整理","model":"m","tokens_in":1,"tokens_out":2` +
		extra + `}}`
}

func failedMsg(task string) string {
	return resEnv + `"event_type":"ai.task_failed","aggregate_type":"ai_task","payload":{"task_id":"` + resTask +
		`","task":"` + task + `","error_code":"INVALID_OUTPUT","retryable":false}}`
}

func newAIResults(f *fakeSummaries) (*aiResults, *bytes.Buffer) {
	var buf bytes.Buffer
	return &aiResults{Log: slog.New(slog.NewJSONHandler(&buf, nil)), Summaries: f}, &buf
}

func handle(a *aiResults, v string) error {
	return a.Handle(context.Background(), kafka.Record{Value: []byte(v)})
}

// TestFR_PL_3_ResultRoutesSummary: ai.summary_completed reaches the summary store with every field; ai.task_failed
// with task=summary reaches Failed with its retryable flag.
func TestFR_PL_3_ResultRoutesSummary(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	a, _ := newAIResults(f)
	require.NoError(t, handle(a, summaryMsg("")))
	require.Equal(t, []claim.SummaryCompleted{{TaskID: resTask, ClaimID: resClaim, EvidenceHash: resHash, Summary: "整理",
		Model: "m", TokensIn: 1, TokensOut: 2}}, f.completed)
	require.NoError(t, handle(a, failedMsg("summary")))
	require.Equal(t, []string{resTask + "/INVALID_OUTPUT/false"}, f.failed)
}

// TestFR_PL_3_ResultOtherTasksSkipped: results this job has no route for yet (pre-check: FR-BT-5, agent A; verify,
// screen) are logged and committed, never applied as summaries.
func TestFR_PL_3_ResultOtherTasksSkipped(t *testing.T) {
	f := &fakeSummaries{}
	a, logs := newAIResults(f)
	for _, v := range []string{
		resEnv + `"event_type":"ai.precheck_completed","payload":{}}`,
		resEnv + `"event_type":"ai.verify_completed","payload":{}}`,
		failedMsg("precheck"),
		failedMsg("screen"),
	} {
		require.NoError(t, handle(a, v))
	}
	assert.Empty(t, f.completed)
	assert.Empty(t, f.failed)
	assert.Equal(t, 4, strings.Count(logs.String(), "without a handler yet"))
}

// TestFR_PL_3_ResultMalformedIsPermanent: a message that can never be applied is Permanent (logged and committed).
func TestFR_PL_3_ResultMalformedIsPermanent(t *testing.T) {
	a, _ := newAIResults(&fakeSummaries{res: claim.ResultApplied})
	for name, v := range map[string]string{
		"not json":       `{"event_type":`,
		"no type":        resEnv + `"payload":{}}`,
		"extra field":    summaryMsg(`,"verdict":"true"`),
		"payload string": resEnv + `"event_type":"ai.summary_completed","payload":"x"}`,
		"bad hash":       strings.Replace(summaryMsg(""), resHash, "ABC", 1),
		"bad claim":      strings.Replace(summaryMsg(""), resClaim, "x", 1),
		"long summary":   strings.Replace(summaryMsg(""), "整理", strings.Repeat("字", claim.SummaryMaxChars+1), 1),
		"version 2":      strings.Replace(summaryMsg(""), `"event_version":1`, `"event_version":2`, 1),
		"failed extra":   strings.Replace(failedMsg("summary"), `"retryable":false`, `"retryable":false,"x":1`, 1),
	} {
		assert.True(t, kafka.IsPermanent(handle(a, v)), name)
	}
}

// TestFR_PL_3_ResultStoreErrors: Redis failing loses only the summary (logged, committed); PostgreSQL failing is
// retried (the error is returned, not Permanent).
func TestFR_PL_3_ResultStoreErrors(t *testing.T) {
	a, _ := newAIResults(&fakeSummaries{err: claim.ErrSummaryStore})
	require.NoError(t, handle(a, summaryMsg("")))
	pg := errors.New("connection refused")
	a, _ = newAIResults(&fakeSummaries{err: pg})
	err := handle(a, summaryMsg(""))
	require.ErrorIs(t, err, pg)
	require.False(t, kafka.IsPermanent(err))
}

// TestFR_PL_3_ResultLogsNoSummaryText: the summary text (derived from evidence bodies) never reaches a log line.
func TestFR_PL_3_ResultLogsNoSummaryText(t *testing.T) {
	a, logs := newAIResults(&fakeSummaries{res: claim.ResultApplied})
	require.NoError(t, handle(a, strings.Replace(summaryMsg(""), "整理", "秘密证据内容", 1)))
	require.NotContains(t, logs.String(), "秘密证据内容")
}

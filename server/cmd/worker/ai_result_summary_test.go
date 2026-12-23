package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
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

// newAIResults is the shared ai-result-handler job (agent A's aiResultHandler) with the summary handler on the fake;
// no pool and no bounty service, so a pre-check result that reached the database would panic.
func newAIResults(f *fakeSummaries) (*aiResultHandler, *bytes.Buffer) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	return &aiResultHandler{Log: log, Summaries: &aiSummaryHandler{Log: log, Summaries: f}}, &buf
}

func handle(a *aiResultHandler, v string) error {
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

// TestFR_PL_3_ResultOtherTasksSkipped: results nobody handles yet (verify, screen) are logged and committed, never
// applied as summaries; pre-check results stay with the pre-check handler (here its parser refuses the empty
// payload) and never reach the summary handler.
func TestFR_PL_3_ResultOtherTasksSkipped(t *testing.T) {
	f := &fakeSummaries{}
	a, logs := newAIResults(f)
	for _, v := range []string{
		resEnv + `"event_type":"ai.verify_completed","payload":{}}`,
		resEnv + `"event_type":"ai.screen_completed","payload":{}}`,
		failedMsg("verify"),
		failedMsg("screen"),
	} {
		require.NoError(t, handle(a, v))
	}
	assert.Equal(t, 4, strings.Count(logs.String(), "without a handler yet"))
	for _, v := range []string{
		resEnv + `"event_type":"ai.precheck_completed","payload":{}}`,
		strings.Replace(failedMsg("precheck"), resTask, "not-a-ulid", 1),
	} {
		require.True(t, kafka.IsPermanent(handle(a, v)), "the pre-check handler took it")
	}
	assert.Empty(t, f.completed)
	assert.Empty(t, f.failed)
	assert.Equal(t, 4, strings.Count(logs.String(), "without a handler yet"), "pre-check results are not logged as unhandled")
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
		"no event_id":    strings.Replace(summaryMsg(""), `"event_id":"0b1c3c58-62c4-4a7e-9a52-0d6c8f4d2b11",`, "", 1),
		"no summary":     strings.Replace(summaryMsg(""), `"summary":"整理",`, "", 1),
		"null model":     strings.Replace(summaryMsg(""), `"model":"m"`, `"model":null`, 1),
		"no tokens_out":  strings.Replace(summaryMsg(""), `,"tokens_out":2`, "", 1),
		"no retryable":   strings.Replace(failedMsg("summary"), `,"retryable":false`, "", 1),
		"no error_code":  strings.Replace(failedMsg("summary"), `"error_code":"INVALID_OUTPUT",`, "", 1),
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

// memMarks is an in-memory eventMarks; err, when set, fails both calls.
type memMarks struct {
	ids map[uuid.UUID]bool
	err error
}

func (m *memMarks) Seen(_ context.Context, id uuid.UUID) (bool, error) { return m.ids[id], m.err }

func (m *memMarks) Mark(_ context.Context, id uuid.UUID) error {
	if m.err != nil {
		return m.err
	}
	m.ids[id] = true
	return nil
}

// TestFR_PL_3_ResultDedupeByEventID: an event_id applied once is skipped on redelivery (CI-D-001 (5)); another
// event_id is applied; a result that was skipped for lack of a route or failed is not marked; a mark store that fails
// does not stop the apply (the task state still deduplicates).
func TestFR_PL_3_ResultDedupeByEventID(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	marks := &memMarks{ids: map[uuid.UUID]bool{}}
	a, _ := newAIResults(f)
	a.Summaries.Seen = marks
	for range 3 {
		require.NoError(t, handle(a, summaryMsg("")))
	}
	require.Len(t, f.completed, 1)
	require.NoError(t, handle(a, strings.Replace(summaryMsg(""), "0b1c3c58", "1b1c3c58", 1)))
	require.Len(t, f.completed, 2)

	require.NoError(t, handle(a, strings.Replace(resEnv, "0b1c3c58", "2b1c3c58", 1)+`"event_type":"ai.verify_completed","payload":{}}`))
	f.err = errors.New("connection refused")
	require.Error(t, handle(a, strings.Replace(summaryMsg(""), "0b1c3c58", "3b1c3c58", 1)))
	require.Len(t, marks.ids, 2, "only applied events are marked")

	g := &fakeSummaries{res: claim.ResultApplied}
	b, _ := newAIResults(g)
	b.Summaries.Seen = &memMarks{ids: map[uuid.UUID]bool{}, err: errors.New("redis down")}
	require.NoError(t, handle(b, summaryMsg("")))
	require.NoError(t, handle(b, summaryMsg("")))
	require.Len(t, g.completed, 2, "without marks both deliveries reach the task-state check")
}

// TestFR_PL_3_ResultEmptyErrorCode: error_code has no minLength in the schema, so an empty code is a valid failure.
func TestFR_PL_3_ResultEmptyErrorCode(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultFailed}
	a, _ := newAIResults(f)
	require.NoError(t, handle(a, strings.Replace(failedMsg("summary"), `"INVALID_OUTPUT"`, `""`, 1)))
	require.Equal(t, []string{resTask + "//false"}, f.failed)
}

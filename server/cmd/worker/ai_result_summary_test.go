package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// fakeSummaries records what the job applied and answers with res/err.
type fakeSummaries struct {
	completed []claim.SummaryCompleted
	failed    []string // task_id/error_code
	res       string
	err       error
}

func (f *fakeSummaries) Completed(_ context.Context, _ pgx.Tx, p claim.SummaryCompleted) (string, error) {
	f.completed = append(f.completed, p)
	return f.res, f.err
}

func (f *fakeSummaries) Failed(_ context.Context, _ pgx.Tx, taskID, code string) (string, error) {
	f.failed = append(f.failed, taskID+"/"+code)
	return f.res, f.err
}

// memOnce is an in-memory onceTx: an event_id is recorded only when fn succeeds (the transaction commits); err, when
// set, fails before fn (the database is down).
type memOnce struct {
	ids map[uuid.UUID]bool
	err error
}

func (m *memOnce) Once(_ context.Context, id uuid.UUID, fn func(tx pgx.Tx) error) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	if m.ids[id] {
		return true, nil
	}
	if err := fn(nil); err != nil {
		return false, err
	}
	m.ids[id] = true
	return false, nil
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
func newAIResults(f *fakeSummaries) (*aiResultHandler, *memOnce, *bytes.Buffer) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	once := &memOnce{ids: map[uuid.UUID]bool{}}
	return &aiResultHandler{Log: log, Summaries: &aiSummaryHandler{Log: log, Summaries: f, Tx: once}}, once, &buf
}

func handle(a *aiResultHandler, v string) error {
	return a.Handle(context.Background(), kafka.Record{Value: []byte(v)})
}

// TestFR_PL_3_ResultRoutesSummary: ai.summary_completed reaches the summary store with every field; ai.task_failed
// with task=summary reaches Failed with its error code.
func TestFR_PL_3_ResultRoutesSummary(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	a, _, _ := newAIResults(f)
	require.NoError(t, handle(a, summaryMsg("")))
	require.Equal(t, []claim.SummaryCompleted{{TaskID: resTask, ClaimID: resClaim, EvidenceHash: resHash, Summary: "整理",
		Model: "m", TokensIn: 1, TokensOut: 2}}, f.completed)
	require.NoError(t, handle(a, strings.Replace(failedMsg("summary"), "0b1c3c58", "1b1c3c58", 1)))
	require.Equal(t, []string{resTask + "/INVALID_OUTPUT"}, f.failed)
}

// TestFR_PL_3_ResultReferencesDecoded (CI-C-008 (9)): an ai.summary_completed with references (a3's summary-v2) is
// accepted and its entries reach the store as sent (the store checks them against PostgreSQL); an empty array too.
func TestFR_PL_3_ResultReferencesDecoded(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	a, _, _ := newAIResults(f)
	const ev = "01JFQ0000000000000000000E1"
	require.NoError(t, handle(a, summaryMsg(`,"references":[{"n":2,"evidence_id":"`+ev+`"},{"evidence_id":"`+resTask+`","n":1}]`)))
	require.NoError(t, handle(a, strings.Replace(summaryMsg(`,"references":[]`), "0b1c3c58", "2b1c3c58", 1)))
	require.Len(t, f.completed, 2)
	require.Equal(t, []claim.SummaryReference{{N: 2, EvidenceID: ev}, {N: 1, EvidenceID: resTask}}, f.completed[0].References)
	require.Empty(t, f.completed[1].References)
}

// TestFR_PL_3_ResultOtherTasksSkipped: results nobody handles yet (verify, screen) are logged and committed, never
// applied as summaries and never recorded in processed_events (the handler added later still sees a replay);
// pre-check results stay with the pre-check handler (here its parser refuses the empty payload).
func TestFR_PL_3_ResultOtherTasksSkipped(t *testing.T) {
	f := &fakeSummaries{}
	a, once, logs := newAIResults(f)
	for _, v := range []string{
		resEnv + `"event_type":"ai.verify_completed","payload":{}}`,
		resEnv + `"event_type":"ai.screen_completed","payload":{}}`,
		failedMsg("verify"),
		failedMsg("screen"),
	} {
		require.NoError(t, handle(a, v))
	}
	assert.Equal(t, 4, strings.Count(logs.String(), "without a handler yet"))
	assert.Empty(t, once.ids, "nothing recorded as processed")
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

// TestFR_PL_3_ResultMalformedIsPermanent: a message that can never be applied is Permanent (logged and committed),
// and it is refused before any transaction.
func TestFR_PL_3_ResultMalformedIsPermanent(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	a, once, _ := newAIResults(f)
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
		"failed task id": strings.Replace(failedMsg("summary"), resTask, "x", 1),
		"failed long":    strings.Replace(failedMsg("summary"), "INVALID_OUTPUT", strings.Repeat("E", 65), 1),
		"no event_id":    strings.Replace(summaryMsg(""), `"event_id":"0b1c3c58-62c4-4a7e-9a52-0d6c8f4d2b11",`, "", 1),
		"no summary":     strings.Replace(summaryMsg(""), `"summary":"整理",`, "", 1),
		"null model":     strings.Replace(summaryMsg(""), `"model":"m"`, `"model":null`, 1),
		"no tokens_out":  strings.Replace(summaryMsg(""), `,"tokens_out":2`, "", 1),
		"no retryable":   strings.Replace(failedMsg("summary"), `,"retryable":false`, "", 1),
		"no error_code":  strings.Replace(failedMsg("summary"), `"error_code":"INVALID_OUTPUT",`, "", 1),
		// CI-C-008 (9): references is an optional array of {n, evidence_id}, additionalProperties false.
		"null references": summaryMsg(`,"references":null`),
		"references obj":  summaryMsg(`,"references":{}`),
		"null reference":  summaryMsg(`,"references":[null]`),
		"ref extra key":   summaryMsg(`,"references":[{"n":1,"evidence_id":"` + resTask + `","x":1}]`),
		"ref no n":        summaryMsg(`,"references":[{"evidence_id":"` + resTask + `"}]`),
		"ref no id":       summaryMsg(`,"references":[{"n":1}]`),
		"ref n 21":        summaryMsg(`,"references":[{"n":21,"evidence_id":"` + resTask + `"}]`),
		"ref n string":    summaryMsg(`,"references":[{"n":"1","evidence_id":"` + resTask + `"}]`),
		"ref bad id":      summaryMsg(`,"references":[{"n":1,"evidence_id":"x"}]`),
	} {
		assert.True(t, kafka.IsPermanent(handle(a, v)), name)
	}
	assert.Empty(t, f.completed)
	assert.Empty(t, f.failed)
	assert.Empty(t, once.ids)
}

// TestFR_PL_3_ResultStoreErrors: a database error is returned (not Permanent), so the consumer retries without
// committing; the event_id is not recorded, so the retry applies it. An invalid result found by the store is Permanent.
func TestFR_PL_3_ResultStoreErrors(t *testing.T) {
	pg := errors.New("connection refused")
	f := &fakeSummaries{err: pg}
	a, once, _ := newAIResults(f)
	err := handle(a, summaryMsg(""))
	require.ErrorIs(t, err, pg)
	require.False(t, kafka.IsPermanent(err))
	require.Empty(t, once.ids)
	f.err, f.res = nil, claim.ResultApplied
	require.NoError(t, handle(a, summaryMsg("")))
	require.Len(t, f.completed, 2, "the retry is applied")

	once.err = pg
	err = handle(a, strings.Replace(summaryMsg(""), "0b1c3c58", "1b1c3c58", 1))
	require.ErrorIs(t, err, pg)
	require.False(t, kafka.IsPermanent(err))

	b, _, _ := newAIResults(&fakeSummaries{err: claim.ErrInvalidResult})
	require.True(t, kafka.IsPermanent(handle(b, summaryMsg(""))))
}

// TestFR_PL_3_ResultLogsNoSummaryText: the summary text (derived from evidence bodies) never reaches a log line.
func TestFR_PL_3_ResultLogsNoSummaryText(t *testing.T) {
	a, _, logs := newAIResults(&fakeSummaries{res: claim.ResultApplied})
	require.NoError(t, handle(a, strings.Replace(summaryMsg(""), "整理", "秘密证据内容", 1)))
	require.NotContains(t, logs.String(), "秘密证据内容")
}

// TestFR_PL_3_ResultDedupeByEventID: an event_id applied once is skipped on redelivery (CI-D-001 (5),
// processed_events); another event_id is applied.
func TestFR_PL_3_ResultDedupeByEventID(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultApplied}
	a, once, logs := newAIResults(f)
	for range 3 {
		require.NoError(t, handle(a, summaryMsg("")))
	}
	require.Len(t, f.completed, 1)
	require.Equal(t, 2, strings.Count(logs.String(), "already applied"))
	require.NoError(t, handle(a, strings.Replace(summaryMsg(""), "0b1c3c58", "1b1c3c58", 1)))
	require.Len(t, f.completed, 2)
	require.Len(t, once.ids, 2)
}

// TestFR_PL_3_ResultEmptyErrorCode: error_code has no minLength in the schema, so an empty code is a valid failure.
func TestFR_PL_3_ResultEmptyErrorCode(t *testing.T) {
	f := &fakeSummaries{res: claim.ResultFailed}
	a, _, _ := newAIResults(f)
	require.NoError(t, handle(a, strings.Replace(failedMsg("summary"), `"INVALID_OUTPUT"`, `""`, 1)))
	require.Equal(t, []string{resTask + "/"}, f.failed)
}

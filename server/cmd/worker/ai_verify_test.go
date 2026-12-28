package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// Unit cases of the verify part of ai-result-handler and of the verify-task writer (FR-BT-11 part 2); no database.

var quietUnitLog = slog.New(slog.NewJSONHandler(io.Discard, nil))

const (
	vTask   = "01JFQ0000000000000000000T1"
	vBounty = "01JFQ0000000000000000000B1"
	vTrace  = "01JFQ0000000000000000000R1"
)

// fakeVerify records what the handler asked of the bounty module.
type fakeVerify struct {
	cfgErr  error
	err     error
	applied bounty.VerifyApplied
	results []bounty.VerifyResult
	failed  []string
	cfgRead int
}

func (f *fakeVerify) VerifyConfig(context.Context) (bounty.VerifyConfig, error) {
	f.cfgRead++
	return bounty.VerifyConfig{}, f.cfgErr
}
func (f *fakeVerify) ApplyVerifyResult(_ context.Context, _ pgx.Tx, _ bounty.VerifyConfig, r bounty.VerifyResult, _ time.Time) (bounty.VerifyApplied, error) {
	f.results = append(f.results, r)
	return f.applied, f.err
}
func (f *fakeVerify) FailVerifyTask(_ context.Context, _ pgx.Tx, taskID string, _ time.Time) (bounty.VerifyApplied, error) {
	f.failed = append(f.failed, taskID)
	return f.applied, f.err
}

// fakeOnce runs fn with a nil tx, or reports a duplicate.
type fakeOnce struct {
	dup   bool
	calls int
}

func (f *fakeOnce) Once(_ context.Context, _ uuid.UUID, fn func(tx pgx.Tx) error) (bool, error) {
	f.calls++
	if f.dup {
		return true, nil
	}
	return false, fn(nil)
}

func newVerifyUnit() (*aiVerifyHandler, *fakeVerify, *fakeOnce) {
	fv, fo := &fakeVerify{applied: bounty.VerifyApplied{Rule: "B2+B5", BountyID: vBounty}}, &fakeOnce{}
	return &aiVerifyHandler{Svc: fv, Tx: fo, Clock: clock.Real{}, AIUserID: adapters.AIUserID, Log: quietUnitLog}, fv, fo
}

func verifyOKPayload() map[string]any {
	return map[string]any{"task_id": vTask, "bounty_id": vBounty, "status": "ok", "trace_id": vTrace, "model": "fake",
		"tokens_in": 10, "tokens_out": 5, "cost_micro_cny": 0,
		"evidence": []map[string]any{{"stance": "refute", "body": "公告原文写明了日期。", "source_url": "https://gov.example/n/1"}},
		"process": map[string]any{"steps": 4, "searches": 2, "sources_read": 2, "sources_used": 1,
			"sources_dropped": []map[string]any{{"url": "https://blog.example/x", "reason": "not_grounded"}},
			"stopped_by":      "finished", "duration_ms": 1200}}
}

func verifyEnv(t *testing.T, eventType string, payload any) resultEnvelope {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return resultEnvelope{EventID: uuid.New(), EventType: eventType, Version: 1, Payload: raw}
}

func TestFR_BT_11_VerifyOKGoesToApplyVerifyResultAsTheAIUser(t *testing.T) {
	h, fv, fo := newVerifyUnit()
	handled, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, verifyOKPayload()))
	require.NoError(t, err)
	assert.True(t, handled)
	require.Len(t, fv.results, 1)
	r := fv.results[0]
	assert.Equal(t, vTask, r.TaskID)
	assert.Equal(t, vBounty, r.BountyID)
	assert.Equal(t, "0000000000000000000000YTA1", r.AIUserID, "UTrust AI, migration 0017")
	assert.Equal(t, []bounty.VerifyEvidence{{Stance: "refute", Body: "公告原文写明了日期。", SourceURL: "https://gov.example/n/1"}}, r.Evidence)
	assert.JSONEq(t, `{"steps":4,"searches":2,"sources_read":2,"sources_used":1,"sources_dropped":[{"url":"https://blog.example/x","reason":"not_grounded"}],"stopped_by":"finished","duration_ms":1200}`,
		string(r.Process), "process is passed on as received; the bounty module validates it")
	assert.Empty(t, fv.failed)
	assert.Equal(t, 1, fv.cfgRead, "config read once, before the transaction")
	assert.Equal(t, 1, fo.calls)
}

func TestFR_BT_11_VerifyWithoutProcessPassesNil(t *testing.T) {
	h, fv, _ := newVerifyUnit()
	p := verifyOKPayload()
	delete(p, "process")
	_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, p))
	require.NoError(t, err)
	require.Len(t, fv.results, 1)
	assert.Nil(t, fv.results[0].Process)
}

func TestFR_BT_11_VerifyFailedAndTaskFailedGoToFailVerifyTask(t *testing.T) {
	h, fv, _ := newVerifyUnit()
	p := verifyOKPayload()
	p["status"], p["evidence"] = "failed", []any{}
	_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, p))
	require.NoError(t, err)
	handled, err := h.Handle(context.Background(), verifyEnv(t, eventTaskFailed,
		map[string]any{"task_id": vTask, "task": "verify", "error_code": "MODEL_UNAVAILABLE", "retryable": true}))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, []string{vTask, vTask}, fv.failed)
	assert.Empty(t, fv.results)
	assert.Zero(t, fv.cfgRead, "a failure needs no submit config")
}

func TestFR_BT_11_VerifyHandlerLeavesOtherResults(t *testing.T) {
	h, fv, fo := newVerifyUnit()
	for name, env := range map[string]resultEnvelope{
		"summary failed":   verifyEnv(t, eventTaskFailed, map[string]any{"task_id": vTask, "task": "summary", "error_code": "X", "retryable": true}),
		"precheck failed":  verifyEnv(t, eventTaskFailed, map[string]any{"task_id": vTask, "task": "precheck", "error_code": "X", "retryable": true}),
		"summary complete": verifyEnv(t, "ai.summary_completed", map[string]any{}),
		"screen complete":  verifyEnv(t, "ai.screen_completed", map[string]any{}),
	} {
		handled, err := h.Handle(context.Background(), env)
		assert.NoError(t, err, name)
		assert.False(t, handled, name)
	}
	assert.Zero(t, fo.calls)
	assert.Empty(t, fv.failed)
}

func TestFR_BT_11_VerifyPayloadOutOfSchemaIsPermanent(t *testing.T) {
	mut := func(f func(p map[string]any)) map[string]any {
		p := verifyOKPayload()
		f(p)
		return p
	}
	item := func(k string, v any) func(p map[string]any) {
		return func(p map[string]any) {
			it := map[string]any{"stance": "support", "body": "x", "source_url": "https://a.example/"}
			if v == nil {
				delete(it, k)
			} else {
				it[k] = v
			}
			p["evidence"] = []any{it}
		}
	}
	cases := map[string]map[string]any{
		"unknown key":         mut(func(p map[string]any) { p["verdict"] = "true" }),
		"no trace_id":         mut(func(p map[string]any) { delete(p, "trace_id") }),
		"no evidence":         mut(func(p map[string]any) { delete(p, "evidence") }),
		"status maybe":        mut(func(p map[string]any) { p["status"] = "maybe" }),
		"bad task ulid":       mut(func(p map[string]any) { p["task_id"] = "x" }),
		"negative tokens":     mut(func(p map[string]any) { p["tokens_in"] = -1 }),
		"model too long":      mut(func(p map[string]any) { p["model"] = strings.Repeat("m", 65) }),
		"item unknown key":    mut(item("verdict", "true")),
		"item not an object":  mut(func(p map[string]any) { p["evidence"] = []any{"x"} }),
		"body a number":       mut(item("body", 7)),
		"evidence an object":  mut(func(p map[string]any) { p["evidence"] = map[string]any{} }),
		"task_failed no code": {"task_id": vTask, "task": "verify", "retryable": true},
	}
	for name, p := range cases {
		h, fv, fo := newVerifyUnit()
		et := eventVerifyComplete
		if strings.HasPrefix(name, "task_failed") {
			et = eventTaskFailed
		}
		handled, err := h.Handle(context.Background(), verifyEnv(t, et, p))
		assert.True(t, handled, name)
		assert.True(t, kafka.IsPermanent(err), "%s: %v", name, err)
		assert.Zero(t, fo.calls, name)
		assert.Empty(t, fv.results, name)
	}
	h, _, _ := newVerifyUnit()
	env := verifyEnv(t, eventVerifyComplete, verifyOKPayload())
	env.Version = 2
	_, err := h.Handle(context.Background(), env)
	assert.True(t, kafka.IsPermanent(err), "a new event_version needs code first")
}

// The content of the evidence and of process (count, lengths, stance, a missing field, the URL scheme, a process that
// breaks its schema) is the bounty module's to judge: B3b there, refunded at once (CI-A-028 (5), CI-A-030 (3)). The
// handler passes it on instead of skipping it, which would freeze the reward until the deadline.
func TestFR_BT_11_VerifySubmissionRulesAreTheBountyModules(t *testing.T) {
	ev := func(stance, body, url string) map[string]any {
		return map[string]any{"stance": stance, "body": body, "source_url": url}
	}
	eleven := make([]map[string]any, 11)
	for i := range eleven {
		eleven[i] = ev("support", "x", "https://a.example/")
	}
	for name, c := range map[string]struct {
		set  func(p map[string]any)
		want []bounty.VerifyEvidence
	}{
		"empty list":     {func(p map[string]any) { p["evidence"] = []any{} }, []bounty.VerifyEvidence{}},
		"empty body ftp": {func(p map[string]any) { p["evidence"] = []any{ev("support", "", "ftp://a.example/")} }, []bounty.VerifyEvidence{{Stance: "support", SourceURL: "ftp://a.example/"}}},
		"11 items":       {func(p map[string]any) { p["evidence"] = eleven }, nil},
		"stance neutral": {func(p map[string]any) { p["evidence"] = []any{ev("neutral", "x", "https://a.example/")} }, []bounty.VerifyEvidence{{Stance: "neutral", Body: "x", SourceURL: "https://a.example/"}}},
		"body missing": {func(p map[string]any) {
			p["evidence"] = []any{map[string]any{"stance": "support", "source_url": "https://a.example/"}}
		}, []bounty.VerifyEvidence{{Stance: "support", SourceURL: "https://a.example/"}}},
		"body 1001 chars": {func(p map[string]any) {
			p["evidence"] = []any{ev("support", strings.Repeat("字", 1001), "https://a.example/")}
		}, nil},
		"process null": {func(p map[string]any) { p["process"] = nil }, nil},
		"process bad":  {func(p map[string]any) { p["process"] = map[string]any{"steps": -1} }, nil},
	} {
		h, fv, _ := newVerifyUnit()
		p := verifyOKPayload()
		c.set(p)
		_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, p))
		require.NoError(t, err, name)
		require.Len(t, fv.results, 1, name)
		if c.want != nil {
			assert.Equal(t, c.want, fv.results[0].Evidence, name)
		}
	}
}

func TestFR_BT_11_VerifyMismatchAndInvalidArePermanent(t *testing.T) {
	for _, e := range []error{bounty.ErrVerifyMismatch, bounty.ErrVerifyInvalid} {
		h, fv, _ := newVerifyUnit()
		fv.err = fmt.Errorf("wrapped: %w", e)
		_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, verifyOKPayload()))
		assert.True(t, kafka.IsPermanent(err), "%v", err)
	}
	h, fv, _ := newVerifyUnit()
	fv.err = errors.New("connection reset")
	_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, verifyOKPayload()))
	require.Error(t, err)
	assert.False(t, kafka.IsPermanent(err), "a database error is retried")
}

func TestFR_BT_11_VerifyRedeliveryAppliesNothing(t *testing.T) {
	h, fv, fo := newVerifyUnit()
	fo.dup = true
	handled, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, verifyOKPayload()))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Empty(t, fv.results)
}

func TestFR_BT_11_VerifyConfigErrorBeforeTheTransaction(t *testing.T) {
	h, fv, fo := newVerifyUnit()
	fv.cfgErr = errors.New("params down")
	_, err := h.Handle(context.Background(), verifyEnv(t, eventVerifyComplete, verifyOKPayload()))
	require.Error(t, err)
	assert.Zero(t, fo.calls)
}

// aiResultHandler routes verify results to Verify before Summaries; without Verify they fall through as before.
func TestFR_BT_11_ResultHandlerRoutesVerifyResults(t *testing.T) {
	v, fv, _ := newVerifyUnit()
	h := &aiResultHandler{Verify: v}
	rec := func(et string, p any) kafka.Record {
		b, err := json.Marshal(map[string]any{"event_id": uuid.New(), "event_type": et, "event_version": 1, "payload": p})
		require.NoError(t, err)
		return kafka.Record{Value: b}
	}
	require.NoError(t, h.Handle(context.Background(), rec(eventVerifyComplete, verifyOKPayload())))
	require.NoError(t, h.Handle(context.Background(), rec(eventTaskFailed,
		map[string]any{"task_id": vTask, "task": "verify", "error_code": "BUDGET_EXHAUSTED", "retryable": false})))
	assert.Len(t, fv.results, 1)
	assert.Equal(t, []string{vTask}, fv.failed)
}

func TestFR_BT_11_VerifyRequestLimits(t *testing.T) {
	assert.NoError(t, checkVerifyRequest(1, nil))
	assert.NoError(t, checkVerifyRequest(3, []string{strings.Repeat("因", 500)}))
	for name, c := range map[string]struct {
		attempt  int
		feedback []string
	}{
		"attempt 0":          {0, nil},
		"attempt 4":          {4, nil},
		"feedback on 1":      {1, []string{"x"}},
		"11 feedback items":  {2, make([]string, 11)},
		"feedback 501 chars": {2, []string{strings.Repeat("因", 501)}},
	} {
		assert.ErrorIs(t, checkVerifyRequest(c.attempt, c.feedback), errVerifyRequest, name)
	}
	v := verifyTasks{Clock: clock.Real{}, NewID: func() string { return vTask }}
	assert.ErrorIs(t, v.NextVerify(context.Background(), nil, vBounty, 1, nil), errVerifyRequest, "the hook never writes attempt 1")
}

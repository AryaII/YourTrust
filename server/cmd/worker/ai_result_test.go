package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

const (
	tTask = "01J00000000000000000000001"
	tBnty = "01J00000000000000000000002"
	tSub  = "01J00000000000000000000003"
)

func completedPayload(mut func(m map[string]any)) json.RawMessage {
	m := map[string]any{
		"task_id": tTask, "bounty_id": tBnty, "submission_id": tSub, "round": 2, "result": "fail",
		"reasons": []string{"缺少来源链接"}, "model": "fake", "tokens_in": 10, "tokens_out": 5, "latency_ms": 7,
	}
	if mut != nil {
		mut(m)
	}
	b, _ := json.Marshal(m)
	return b
}

// TestFR_BT_5_ParsePrecheckCompleted: the payload schema of ai.precheck_completed (required fields, ULIDs, round 1–3,
// result pass|fail, at most 10 reasons of at most 300 characters, model at most 64, counters ≥ 0, no extra key).
// Anything else is a permanent error: the message can never apply and is skipped, not retried.
func TestFR_BT_5_ParsePrecheckCompleted(t *testing.T) {
	r, err := parsePrecheckCompleted(completedPayload(nil))
	require.NoError(t, err)
	require.Equal(t, tTask, r.TaskID)
	require.Equal(t, 2, r.Round)
	require.False(t, r.Pass)
	require.Equal(t, []string{"缺少来源链接"}, r.Reasons)

	r, err = parsePrecheckCompleted(completedPayload(func(m map[string]any) {
		m["result"], m["reasons"] = "pass", []string{}
		m["round"] = 3
	}))
	require.NoError(t, err)
	require.True(t, r.Pass)

	reasons := make([]string, 11)
	for i := range reasons {
		reasons[i] = "r"
	}
	for name, mut := range map[string]func(m map[string]any){
		"missing reasons":   func(m map[string]any) { delete(m, "reasons") },
		"missing task_id":   func(m map[string]any) { delete(m, "task_id") },
		"extra key":         func(m map[string]any) { m["verdict"] = "true" },
		"round 0":           func(m map[string]any) { m["round"] = 0 },
		"round 4":           func(m map[string]any) { m["round"] = 4 },
		"result unknown":    func(m map[string]any) { m["result"] = "maybe" },
		"bounty not a ULID": func(m map[string]any) { m["bounty_id"] = "x" },
		"11 reasons":        func(m map[string]any) { m["reasons"] = reasons },
		"long reason":       func(m map[string]any) { m["reasons"] = []string{strings.Repeat("长", 301)} },
		"long model":        func(m map[string]any) { m["model"] = strings.Repeat("m", 65) },
		"negative tokens":   func(m map[string]any) { m["tokens_in"] = -1 },
		"round is a string": func(m map[string]any) { m["round"] = "1" },
	} {
		_, err := parsePrecheckCompleted(completedPayload(mut))
		require.Error(t, err, name)
		require.True(t, kafka.IsPermanent(err), name)
	}
	r, err = parsePrecheckCompleted(completedPayload(func(m map[string]any) { m["reasons"] = []string{strings.Repeat("长", 300)} }))
	require.NoError(t, err, "300 characters (not bytes) is the limit")
	require.Len(t, r.Reasons, 1)
}

// TestFR_BT_5_E54_ParseTaskFailed: a pre-check ai.task_failed is this handler's (B9b); summary, verify and screen
// failures are not (left for their handlers); a task outside the enum or a malformed payload is permanent.
func TestFR_BT_5_E54_ParseTaskFailed(t *testing.T) {
	f, mine, err := parseTaskFailed(json.RawMessage(`{"task_id":"` + tTask + `","task":"precheck","error_code":"MODEL_UNAVAILABLE","retryable":true}`))
	require.NoError(t, err)
	require.True(t, mine)
	require.Equal(t, "MODEL_UNAVAILABLE", f.ErrorCode)
	require.True(t, f.Retryable)

	for _, task := range []string{"summary", "verify", "screen"} {
		_, mine, err := parseTaskFailed(json.RawMessage(`{"task_id":"` + tTask + `","task":"` + task + `","error_code":"X","retryable":false}`))
		require.NoError(t, err, task)
		require.False(t, mine, task)
	}
	for _, bad := range []string{
		`{"task_id":"` + tTask + `","task":"judge","error_code":"X","retryable":false}`,
		`{"task_id":"` + tTask + `","task":"precheck","error_code":"X"}`,
		`{"task_id":"x","task":"precheck","error_code":"X","retryable":false}`,
		`{"task_id":"` + tTask + `","task":"precheck","error_code":"` + strings.Repeat("E", 65) + `","retryable":false}`,
		`{"task_id":"` + tTask + `","task":"precheck","error_code":"X","retryable":false,"bounty_id":"` + tBnty + `"}`,
		`[]`,
	} {
		_, _, err := parseTaskFailed(json.RawMessage(bad))
		require.Error(t, err, bad)
		require.True(t, kafka.IsPermanent(err), bad)
	}
}

// TestFR_BT_5_HandleSkipsOtherEvents: messages that are not this handler's are acknowledged without touching the
// database (the pool is nil here); a broken envelope or an unknown event_version is permanent.
func TestFR_BT_5_HandleSkipsOtherEvents(t *testing.T) {
	h := &aiResultHandler{}
	ctx := context.Background()
	env := func(typ string, ver int, payload string) kafka.Record {
		return kafka.Record{Value: []byte(`{"event_id":"8f0c3c52-2f43-5b0e-9d6a-1f7c2b9a4e11","event_type":"` + typ +
			`","event_version":` + string(rune('0'+ver)) + `,"payload":` + payload + `}`)}
	}
	require.NoError(t, h.Handle(ctx, env("ai.summary_completed", 1, `{}`)))
	require.NoError(t, h.Handle(ctx, env("ai.task_failed", 1, `{"task_id":"`+tTask+`","task":"summary","error_code":"X","retryable":true}`)))

	for name, r := range map[string]kafka.Record{
		"not JSON":       {Value: []byte("{")},
		"no event_id":    {Value: []byte(`{"event_type":"ai.precheck_completed","event_version":1,"payload":{}}`)},
		"version 2":      env("ai.precheck_completed", 2, string(completedPayload(nil))),
		"failed v2":      env("ai.task_failed", 2, `{}`),
		"bad completion": env("ai.precheck_completed", 1, `{"task_id":"x"}`),
	} {
		err := h.Handle(ctx, r)
		require.Error(t, err, name)
		require.True(t, kafka.IsPermanent(err), name)
	}
}

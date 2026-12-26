package review

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
)

func ptr(s string) *string { return &s }

// TestFR_RV_1_Decide: two identical decisions other than insufficient make the verdict (C2), anything else is no
// verdict (C3); R1 marks the lone reviewer of a 2:1 between supported and refuted, in both directions, and never an
// insufficient third vote.
func TestFR_RV_1_Decide(t *testing.T) {
	cases := []struct {
		name            string
		a, b, c         string
		result          string
		dissent, decide *string
	}{
		{"three supported", "supported", "supported", "supported", "supported", nil, nil},
		{"three refuted", "refuted", "refuted", "refuted", "refuted", nil, nil},
		{"2 supported : 1 refuted (R1)", "supported", "supported", "refuted", "supported", ptr("c"), ptr("refuted")},
		{"2 refuted : 1 supported (R1 mirror)", "refuted", "supported", "refuted", "refuted", ptr("b"), ptr("supported")},
		{"2 supported : 1 insufficient, no dissent", "supported", "insufficient", "supported", "supported", nil, nil},
		{"2 refuted : 1 insufficient, no dissent", "insufficient", "refuted", "refuted", "refuted", nil, nil},
		{"one of each (C3)", "supported", "refuted", "insufficient", "no_verdict", nil, nil},
		{"2 insufficient : 1 supported (C3)", "insufficient", "insufficient", "supported", "no_verdict", nil, nil},
		{"three insufficient (C3)", "insufficient", "insufficient", "insufficient", "no_verdict", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := Decide(map[string]string{"a": tc.a, "b": tc.b, "c": tc.c})
			assert.Equal(t, tc.result, out.Result)
			assert.Equal(t, tc.dissent, out.DissentReviewer)
			assert.Equal(t, tc.decide, out.DissentDecision)
		})
	}
}

// TestFR_RV_1_Draw_ThreeDistinctInIDOrder: a draw returns 3 distinct candidates in ascending id order (the order of
// the rows and of review.panel_opened does not reveal the draw), and every candidate when there are at most 3.
func TestFR_RV_1_Draw_ThreeDistinctInIDOrder(t *testing.T) {
	cands := []string{"a", "b", "c", "d", "e", "f", "g"}
	r := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		got := Draw(cands, nil, 3, r.Float64)
		require.Len(t, got, 3)
		require.True(t, sort.StringsAreSorted(got), "%v", got)
		require.NotEqual(t, got[0], got[1])
		require.NotEqual(t, got[1], got[2])
	}
	assert.Equal(t, []string{"a", "b"}, Draw([]string{"a", "b"}, nil, 3, r.Float64))
	assert.Equal(t, []string{"a", "b", "c"}, Draw([]string{"a", "b", "c"}, map[string]int64{"a": 50}, 3, r.Float64))
}

// TestFR_RV_1_Draw_WeightIsOneOverOnePlusPending: one draw picks a candidate with probability proportional to
// 1/(1+pending) (PRD 「待办越少权重越高」): with weights 1 and 1/2 the first wins 2/3 of the draws.
func TestFR_RV_1_Draw_WeightIsOneOverOnePlusPending(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	const n = 60000
	wins := 0
	for range n {
		if Draw([]string{"a", "b"}, map[string]int64{"b": 1}, 1, r.Float64)[0] == "a" {
			wins++
		}
	}
	assert.InDelta(t, 2.0/3.0, float64(wins)/n, 0.01)
}

// TestFR_RV_1_Draw_FewerOpenTasksChosenMoreOften: in a panel of 3 out of 6, idle reviewers are chosen far more
// often than reviewers with 9 open tasks each, but a busy reviewer is still chosen sometimes (random, not a queue).
func TestFR_RV_1_Draw_FewerOpenTasksChosenMoreOften(t *testing.T) {
	cands := []string{"busy1", "busy2", "busy3", "idle1", "idle2", "idle3"}
	pending := map[string]int64{"busy1": 9, "busy2": 9, "busy3": 9}
	r := rand.New(rand.NewPCG(3, 5))
	count := map[string]int{}
	for range 20000 {
		for _, c := range Draw(cands, pending, 3, r.Float64) {
			count[c]++
		}
	}
	idle := count["idle1"] + count["idle2"] + count["idle3"]
	busy := count["busy1"] + count["busy2"] + count["busy3"]
	assert.Greater(t, idle, 4*busy, "idle %d, busy %d", idle, busy)
	assert.Positive(t, busy)
}

// TestFR_RV_1_Conflicts: the creator, every evidence author and every earlier recusal on the claim are excluded,
// once each, sorted (CI-B-017).
func TestFR_RV_1_Conflicts(t *testing.T) {
	got := Conflicts("c", []string{"e2", "e1", "c"}, []string{"r1", "e1"})
	assert.Equal(t, []string{"c", "e1", "e2", "r1"}, got)
	assert.Equal(t, []string{"c"}, Conflicts("c", nil, nil))
}

func requireValidation(t *testing.T, err error, field string) {
	t.Helper()
	var e *yterr.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, http.StatusBadRequest, e.Status)
	assert.Contains(t, fmt.Sprint(e.Details), "{"+field+" ")
}

// TestFR_RV_2_ParseVote: the decision is one of three values and the reason is required, 10–500 characters after
// trimming (ReviewVoteRequest), with no control characters: a public, signed reason.
func TestFR_RV_2_ParseVote(t *testing.T) {
	in, err := ParseVote([]byte(`{"decision":"refuted","reason":"  官方通报与图片时间不一致，证据二已反驳  "}`))
	require.NoError(t, err)
	assert.Equal(t, VoteInput{Decision: "refuted", Reason: "官方通报与图片时间不一致，证据二已反驳"}, in)

	_, err = ParseVote([]byte(`{"decision":"insufficient","reason":"一二三四五六七八九十"}`))
	require.NoError(t, err, "exactly 10 characters")
	_, err = ParseVote([]byte(`{"decision":"supported","reason":"` + strings.Repeat("字", 500) + `"}`))
	require.NoError(t, err, "exactly 500 characters")

	cases := map[string]struct{ body, field string }{
		"not json":         {`{"decision":`, "body"},
		"two objects":      {`{"decision":"supported","reason":"一二三四五六七八九十"}{}`, "body"},
		"no decision":      {`{"reason":"一二三四五六七八九十"}`, "decision"},
		"unknown decision": {`{"decision":"true","reason":"一二三四五六七八九十"}`, "decision"},
		"no reason":        {`{"decision":"supported"}`, "reason"},
		"9 characters":     {`{"decision":"supported","reason":"一二三四五六七八九"}`, "reason"},
		"padded to 10":     {`{"decision":"supported","reason":"   一二三四五六七八九   "}`, "reason"},
		"501 characters":   {`{"decision":"supported","reason":"` + strings.Repeat("字", 501) + `"}`, "reason"},
		"control char":     {`{"decision":"supported","reason":"一二三四五\u0000六七八九十"}`, "reason"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseVote([]byte(tc.body))
			requireValidation(t, err, tc.field)
		})
	}
}

package bounty

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func item(fields map[string]any) map[string]any {
	m := map[string]any{"stance": "support", "body": "原文截图和发布时间"}
	for k, v := range fields {
		if v == nil {
			delete(m, k)
			continue
		}
		m[k] = v
	}
	return m
}

func submitBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// parseFields runs ParseSubmit and returns the reported field names (nil when the body is valid).
func parseFields(t *testing.T, body []byte) []string {
	t.Helper()
	_, err := ParseSubmit(body)
	if err == nil {
		return nil
	}
	var ye *yterr.Error
	require.True(t, errors.As(err, &ye), err)
	assert.Equal(t, http.StatusBadRequest, ye.Status)
	assert.Equal(t, oapi.VALIDATIONFAILED, ye.Code)
	var out []string
	for _, f := range ye.Details.(map[string]any)["fields"].([]yterr.FieldError) {
		out = append(out, f.Field)
	}
	return out
}

// E52: an item with neither a source link nor a material, or more than 10 items, is refused field by field.
func TestFR_BT_4_E52_ParseSubmit(t *testing.T) {
	url := "https://example.com/a"
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = item(map[string]any{"source_url": url})
		}
		return out
	}
	cases := []struct {
		name string
		body any
		want []string
	}{
		{"source only", map[string]any{"evidence": []any{item(map[string]any{"source_url": url})}}, nil},
		{"material only", map[string]any{"evidence": []any{item(map[string]any{"material_keys": []string{"u/01ABC/a.png"}})}}, nil},
		{"both, 10 items, note", map[string]any{"evidence": many(10), "note": "补充说明"}, nil},
		{"note null", map[string]any{"evidence": many(1), "note": nil}, nil},
		{"E52 no source no material", map[string]any{"evidence": []any{item(nil)}}, []string{"evidence[0].source_url"}},
		{"E52 empty materials and null url", map[string]any{"evidence": []any{item(map[string]any{"material_keys": []string{}})}}, []string{"evidence[0].source_url"}},
		{"E52 second item", map[string]any{"evidence": []any{item(map[string]any{"source_url": url}), item(nil)}}, []string{"evidence[1].source_url"}},
		{"E52 11 items", map[string]any{"evidence": many(11)}, []string{"evidence"}},
		{"no items", map[string]any{"evidence": []any{}}, []string{"evidence"}},
		{"evidence missing", map[string]any{}, []string{"evidence"}},
		{"evidence null", map[string]any{"evidence": nil}, []string{"evidence"}},
		{"evidence not array", map[string]any{"evidence": "x"}, []string{"evidence"}},
		{"item not object", map[string]any{"evidence": []any{"x"}}, []string{"evidence[0]"}},
		{"bad stance", map[string]any{"evidence": []any{item(map[string]any{"source_url": url, "stance": "neutral"})}}, []string{"evidence[0].stance"}},
		{"empty body", map[string]any{"evidence": []any{item(map[string]any{"source_url": url, "body": "   "})}}, []string{"evidence[0].body"}},
		{"body 1001", map[string]any{"evidence": []any{item(map[string]any{"source_url": url, "body": strings.Repeat("字", 1001)})}}, []string{"evidence[0].body"}},
		{"body control", map[string]any{"evidence": []any{item(map[string]any{"source_url": url, "body": "a\x00b"})}}, []string{"evidence[0].body"}},
		{"ftp url", map[string]any{"evidence": []any{item(map[string]any{"source_url": "ftp://example.com"})}}, []string{"evidence[0].source_url"}},
		{"upper-case scheme", map[string]any{"evidence": []any{item(map[string]any{"source_url": "HTTPS://example.com"})}}, []string{"evidence[0].source_url"}},
		{"no host", map[string]any{"evidence": []any{item(map[string]any{"source_url": "https://"})}}, []string{"evidence[0].source_url"}},
		{"url with space", map[string]any{"evidence": []any{item(map[string]any{"source_url": "https://a.com/x y"})}}, []string{"evidence[0].source_url"}},
		{"url 2049", map[string]any{"evidence": []any{item(map[string]any{"source_url": "https://a.com/" + strings.Repeat("a", 2049-14)})}}, []string{"evidence[0].source_url"}},
		{"6 materials", map[string]any{"evidence": []any{item(map[string]any{"material_keys": []string{"a", "b", "c", "d", "e", "f"}})}}, []string{"evidence[0].material_keys"}},
		{"bad material key", map[string]any{"evidence": []any{item(map[string]any{"material_keys": []string{"../x"}})}}, []string{"evidence[0].material_keys"}},
		{"empty material key", map[string]any{"evidence": []any{item(map[string]any{"material_keys": []string{""}})}}, []string{"evidence[0].material_keys"}},
		{"note 1001", map[string]any{"evidence": many(1), "note": strings.Repeat("字", 1001)}, []string{"note"}},
		{"note not string", map[string]any{"evidence": many(1), "note": 3}, []string{"note"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, parseFields(t, submitBody(t, c.body)))
		})
	}
	for _, raw := range []string{"", "null", "[]", "{", `"x"`} {
		assert.Equal(t, []string{"body"}, parseFields(t, []byte(raw)), "body %q", raw)
	}
}

// The URL of exactly 2048 characters and a 1000-character body are accepted; values are stored trimmed.
func TestFR_BT_4_ParseSubmitBoundaries(t *testing.T) {
	u := "https://a.com/" + strings.Repeat("a", 2048-14)
	require.Len(t, u, 2048)
	in, err := ParseSubmit(submitBody(t, map[string]any{
		"evidence": []any{item(map[string]any{"source_url": u, "body": "  " + strings.Repeat("字", 1000) + " "})},
		"note":     "  ",
	}))
	require.NoError(t, err)
	require.Len(t, in.Evidence, 1)
	assert.Equal(t, u, *in.Evidence[0].SourceUrl)
	assert.Equal(t, strings.Repeat("字", 1000), in.Evidence[0].Body)
	assert.Nil(t, in.Evidence[0].MaterialKeys)
	assert.Nil(t, in.Note, "a blank note is stored as NULL")
}

func TestFR_BT_4_SubmitAndDeadlineRules(t *testing.T) {
	r, ok := Lookup(StatusInProgress, TrigSubmit)
	require.True(t, ok)
	assert.Equal(t, Rule{"B5", StatusInProgress, TrigSubmit, StatusAIPrecheck, "submitted", ActorUser, nil}, r)

	r, ok = Lookup(StatusOpen, TrigDeadlinePassed)
	require.True(t, ok)
	assert.Equal(t, Rule{"B3", StatusOpen, TrigDeadlinePassed, StatusRefunded, "no_taker", ActorSystem, refundRelease}, r)

	r, ok = Lookup(StatusInProgress, TrigDeadlinePassed)
	require.True(t, ok)
	assert.Equal(t, Rule{"B6", StatusInProgress, TrigDeadlinePassed, StatusRefunded, "deadline_missed", ActorSystem, refundRelease}, r)

	for _, s := range AllStatuses {
		_, sub := Lookup(s, TrigSubmit)
		assert.Equal(t, s == StatusInProgress, sub, fmt.Sprintf("submit from %s", s))
		_, exp := Lookup(s, TrigDeadlinePassed)
		assert.Equal(t, s == StatusOpen || s == StatusInProgress, exp, fmt.Sprintf("deadline from %s", s))
	}
}

package moderation

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	var e *yterr.Error
	require.True(t, errors.As(err, &e), "a validation error")
	fs, ok := e.Details.([]yterr.FieldError)
	if !ok {
		d, ok2 := e.Details.(map[string]any)
		require.True(t, ok2, "details carry the fields: %#v", e.Details)
		fs, _ = d["fields"].([]yterr.FieldError)
	}
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Field)
	}
	return out
}

// TestFR_MD_1_ParseReport: the ReportRequest enums (five target types including evidence, seven categories), a ULID
// target, an optional detail of at most 1000 characters that is trimmed and dropped when blank.
func TestFR_MD_1_ParseReport(t *testing.T) {
	id := ids.NewULID()
	for _, tt := range []string{"claim", "comment", "evidence", "bounty", "user"} {
		in, err := ParseReport([]byte(`{"target_type":"` + tt + `","target_id":"` + id + `","category":"fake_evidence"}`))
		require.NoError(t, err, tt)
		assert.Equal(t, tt, in.TargetType)
		assert.Nil(t, in.Detail)
	}
	for _, c := range reportCategories {
		_, err := ParseReport([]byte(`{"target_type":"claim","target_id":"` + id + `","category":"` + c + `"}`))
		require.NoError(t, err, c)
	}
	in, err := ParseReport([]byte(`{"target_type":"user","target_id":"` + id + `","category":"other","detail":"  广告账号  "}`))
	require.NoError(t, err)
	require.NotNil(t, in.Detail)
	assert.Equal(t, "广告账号", *in.Detail)
	in, err = ParseReport([]byte(`{"target_type":"user","target_id":"` + id + `","category":"other","detail":"   "}`))
	require.NoError(t, err)
	assert.Nil(t, in.Detail, "a blank detail is stored as NULL")
	_, err = ParseReport([]byte(`{"target_type":"user","target_id":"` + id + `","category":"other","detail":"` + strings.Repeat("字", 1000) + `"}`))
	require.NoError(t, err, "1000 characters are allowed")

	for name, c := range map[string]struct {
		body   string
		fields []string
	}{
		"not json":         {`[1]`, []string{"body"}},
		"unknown type":     {`{"target_type":"ticket","target_id":"` + id + `","category":"other"}`, []string{"target_type"}},
		"bad id":           {`{"target_type":"claim","target_id":"x","category":"other"}`, []string{"target_id"}},
		"unknown category": {`{"target_type":"claim","target_id":"` + id + `","category":"spam"}`, []string{"category"}},
		"detail too long": {`{"target_type":"claim","target_id":"` + id + `","category":"other","detail":"` +
			strings.Repeat("字", 1001) + `"}`, []string{"detail"}},
		"detail not text": {`{"target_type":"claim","target_id":"` + id + `","category":"other","detail":5}`, []string{"detail"}},
		"all missing":     {`{}`, []string{"target_type", "target_id", "category"}},
	} {
		_, err := ParseReport([]byte(c.body))
		require.Error(t, err, name)
		assert.ElementsMatch(t, c.fields, fieldsOf(t, err), name)
	}
}

// TestFR_MD_3_Summary: the one line of 我的工单 names the target type and the caller's own category for a report, the
// kind otherwise.
func TestFR_MD_3_Summary(t *testing.T) {
	assert.Equal(t, "举报评论：虚假证据", summary("report", "comment", "fake_evidence"))
	assert.Equal(t, "举报用户：广告灰产", summary("report", "user", "ad_spam"))
	assert.Equal(t, "举报说法", summary("report", "claim", ""))
	assert.Equal(t, "咨询", summary("inquiry", "", ""))
	assert.Equal(t, "仲裁申请", summary("arbitration_request", "arbitration", ""))
	assert.Nil(t, result(nil))
	assert.Nil(t, result([]byte(`{"basis":"x"}`)))
	r := result([]byte(`{"action":"fold","basis":"依据"}`))
	require.NotNil(t, r)
	assert.Equal(t, "fold", *r)
}

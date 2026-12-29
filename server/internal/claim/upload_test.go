package claim

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_CL_5_ParsePresign: PresignRequest rules: filename 1–200 characters without control characters, one of the
// four types, size 1 byte to 10 MB as an integer; every field error is listed.
func TestFR_CL_5_ParsePresign(t *testing.T) {
	in, err := ParsePresign(evBody(t, map[string]any{"filename": "截图.png", "mime": "image/png", "size_bytes": MaxMaterialBytes}))
	require.NoError(t, err)
	require.Equal(t, PresignInput{Filename: "截图.png", Mime: "image/png", Size: MaxMaterialBytes, Purpose: PurposeEvidence}, in)
	_, err = ParsePresign(evBody(t, map[string]any{"filename": strings.Repeat("名", FilenameMax), "mime": "application/pdf", "size_bytes": 1}))
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		body map[string]any
		want map[string]string
	}{
		"empty":       {map[string]any{}, map[string]string{"filename": "length", "mime": "enum", "size_bytes": "range"}},
		"blank name":  {map[string]any{"filename": "  ", "mime": "image/png", "size_bytes": 1}, map[string]string{"filename": "length"}},
		"long name":   {map[string]any{"filename": strings.Repeat("a", FilenameMax+1), "mime": "image/png", "size_bytes": 1}, map[string]string{"filename": "length"}},
		"newline":     {map[string]any{"filename": "a\nb.png", "mime": "image/png", "size_bytes": 1}, map[string]string{"filename": "charset"}},
		"bidi":        {map[string]any{"filename": "a\u202egnp.exe", "mime": "image/png", "size_bytes": 1}, map[string]string{"filename": "charset"}},
		"html":        {map[string]any{"filename": "a.html", "mime": "text/html", "size_bytes": 1}, map[string]string{"mime": "enum"}},
		"svg":         {map[string]any{"filename": "a.svg", "mime": "image/svg+xml", "size_bytes": 1}, map[string]string{"mime": "enum"}},
		"zero":        {map[string]any{"filename": "a.png", "mime": "image/png", "size_bytes": 0}, map[string]string{"size_bytes": "range"}},
		"too large":   {map[string]any{"filename": "a.png", "mime": "image/png", "size_bytes": MaxMaterialBytes + 1}, map[string]string{"size_bytes": "range"}},
		"fraction":    {map[string]any{"filename": "a.png", "mime": "image/png", "size_bytes": 1.5}, map[string]string{"size_bytes": "range"}},
		"string size": {map[string]any{"filename": "a.png", "mime": "image/png", "size_bytes": "10"}, map[string]string{"size_bytes": "range"}},
	} {
		_, err := ParsePresign(evBody(t, tc.body))
		require.Equal(t, tc.want, rules(t, err), name)
	}
	_, err = ParsePresign([]byte("["))
	require.Equal(t, map[string]string{"body": "json"}, rules(t, err))
}

// TestFR_AC_2_PresignPurpose (CI-B-030 (5)): purpose absent is evidence; evidence and certification are accepted;
// any other value, null or a non-string is 400 on purpose.
func TestFR_AC_2_PresignPurpose(t *testing.T) {
	base := func(p any, set bool) map[string]any {
		b := map[string]any{"filename": "id.png", "mime": "image/png", "size_bytes": 10}
		if set {
			b["purpose"] = p
		}
		return b
	}
	in, err := ParsePresign(evBody(t, base(nil, false)))
	require.NoError(t, err)
	require.Equal(t, PurposeEvidence, in.Purpose)
	for _, p := range []Purpose{PurposeEvidence, PurposeCertification} {
		in, err := ParsePresign(evBody(t, base(string(p), true)))
		require.NoError(t, err)
		require.Equal(t, p, in.Purpose)
	}
	for _, bad := range []any{"avatar", "", "Evidence", nil, 1, []string{"evidence"}} {
		_, err := ParsePresign(evBody(t, base(bad, true)))
		require.Equal(t, map[string]string{"purpose": "enum"}, rules(t, err), "%v", bad)
	}
}

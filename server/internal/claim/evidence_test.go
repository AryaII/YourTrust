package claim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func evBody(t *testing.T, m map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return b
}

// rules returns field → rule of a VALIDATION_FAILED error.
func rules(t *testing.T, err error) map[string]string {
	t.Helper()
	var e *yterr.Error
	require.True(t, errors.As(err, &e), "want *yterr.Error, got %v", err)
	require.Equal(t, http.StatusBadRequest, e.Status)
	require.Equal(t, oapi.VALIDATIONFAILED, e.Code)
	out := map[string]string{}
	for _, f := range e.Details.(map[string]any)["fields"].([]yterr.FieldError) {
		out[f.Field] = f.Rule
	}
	return out
}

// TestFR_CL_5_ParseEvidence: accepted bodies (link, materials, both; trimmed body; 1000 characters; line breaks).
func TestFR_CL_5_ParseEvidence(t *testing.T) {
	in, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "  原文\r\n截图  ", "source_url": "https://a.cn/x"}))
	require.NoError(t, err)
	require.Equal(t, EvidenceInput{Stance: "support", Body: "原文\n截图", SourceURL: ptr("https://a.cn/x"), Keys: nil}, in)

	in, err = ParseEvidence(evBody(t, map[string]any{"stance": "refute", "body": strings.Repeat("证", EvidenceBodyMax), "material_keys": []string{"k/1", "k/2"}}))
	require.NoError(t, err)
	require.Equal(t, []string{"k/1", "k/2"}, in.Keys)
	require.Nil(t, in.SourceURL)

	in, err = ParseEvidence(evBody(t, map[string]any{"stance": "refute", "body": "b", "source_url": "http://a.cn", "material_keys": nil}))
	require.NoError(t, err)
	require.Empty(t, in.Keys)
}

func ptr(s string) *string { return &s }

// TestFR_CL_5_E31_ParseEvidenceSource (E31): not http or https, no host, too long, white space, or no source at all.
func TestFR_CL_5_E31_ParseEvidenceSource(t *testing.T) {
	for name, url := range map[string]any{
		"ftp": "ftp://a.cn", "data": "data:text/html,x", "upper case": "HTTP://a.cn", "no host": "http://",
		"space": "https://a.cn/a b", "too long": "https://a.cn/" + strings.Repeat("a", SourceURLMax), "number": 7,
		"relative": "//a.cn/x",
	} {
		_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b", "source_url": url}))
		require.Equal(t, map[string]string{"source_url": "url"}, rules(t, err), name)
	}
	_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b"}))
	require.Equal(t, map[string]string{"source_url": "source_required"}, rules(t, err))
	_, err = ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b", "source_url": "https://a.cn/" + strings.Repeat("a", SourceURLMax-len("https://a.cn/"))}))
	require.NoError(t, err, "2048 characters is the maximum")
}

// TestFR_CL_5_E52_ParseEvidenceMaterials (E52): an empty list is no material; more than 5, repeated, or malformed
// keys are refused; the source rule is reported only when both fields are well formed.
func TestFR_CL_5_E52_ParseEvidenceMaterials(t *testing.T) {
	_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b", "material_keys": []string{}}))
	require.Equal(t, map[string]string{"source_url": "source_required"}, rules(t, err))
	for name, keys := range map[string]any{
		"six": []string{"a", "b", "c", "d", "e", "f"}, "repeated": []string{"a", "a"}, "empty key": []string{""},
		"dot dot": []string{"a/../b"}, "non-ascii": []string{"材料"}, "control": []string{"a\x01"},
		"too long": []string{strings.Repeat("k", MaterialKeyMax+1)}, "object": map[string]any{}, "numbers": []int{1},
	} {
		_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b", "material_keys": keys}))
		require.Equal(t, map[string]string{"material_keys": "material_key"}, rules(t, err), name)
	}
	_, err = ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": "b", "material_keys": []string{strings.Repeat("k", MaterialKeyMax)}}))
	require.NoError(t, err)
}

// TestFR_CL_5_ParseEvidenceFields: stance and body rules; every field error is listed; malformed JSON.
func TestFR_CL_5_ParseEvidenceFields(t *testing.T) {
	_, err := ParseEvidence(evBody(t, map[string]any{"body": "", "source_url": "ftp://x"}))
	require.Equal(t, map[string]string{"stance": "enum", "body": "length", "source_url": "url"}, rules(t, err))
	for name, body := range map[string]any{
		"spaces": "   ", "zero width": "\u200b", "too long": strings.Repeat("字", EvidenceBodyMax+1), "number": 1,
	} {
		_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": body, "source_url": "https://a.cn"}))
		require.Equal(t, map[string]string{"body": "length"}, rules(t, err), name)
	}
	for name, body := range map[string]string{"bell": "a\x07b", "bidi": "a\u202eb"} {
		_, err := ParseEvidence(evBody(t, map[string]any{"stance": "support", "body": body, "source_url": "https://a.cn"}))
		require.Equal(t, map[string]string{"body": "charset"}, rules(t, err), name)
	}
	for _, s := range []any{"Support", "neutral", nil} {
		_, err := ParseEvidence(evBody(t, map[string]any{"stance": s, "body": "b", "source_url": "https://a.cn"}))
		require.Equal(t, map[string]string{"stance": "enum"}, rules(t, err))
	}
	for _, raw := range []string{"", "[]", "{", "null"} {
		_, err := ParseEvidence([]byte(raw))
		require.Equal(t, map[string]string{"body": "json"}, rules(t, err), raw)
	}
}

// TestFR_CL_5_NoMaterials: the production verifier until MinIO ships accepts nothing, and its error is a 400 on
// material_keys (conventions §4: 422 is only IDEMPOTENCY_KEY_REUSED). An invalid key is a 400 too; any other error
// stays an error (500).
func TestFR_CL_5_NoMaterials(t *testing.T) {
	m, err := NoMaterials{}.Verify(context.Background(), "u", []string{"k"})
	require.Nil(t, m)
	require.ErrorIs(t, err, ErrMaterialsUnavailable)
	_, err = NoMaterials{}.DownloadURL(context.Background(), "k")
	require.ErrorIs(t, err, ErrMaterialsUnavailable)

	require.Equal(t, map[string]string{"material_keys": "unavailable"}, rules(t, MaterialError(err)))
	require.Equal(t, map[string]string{"material_keys": "material_key"}, rules(t, MaterialError(errors.Join(errors.New("k"), ErrMaterialInvalid))))
	other := errors.New("boom")
	require.Equal(t, other, MaterialError(other))
	require.IsType(t, NoMaterials{}, materials(nil), "a module without a verifier refuses materials")
}

// TestFR_CL_5_SourceType: the evidence.submitted source_type enum.
func TestFR_CL_5_SourceType(t *testing.T) {
	require.Equal(t, "link", sourceType(true, 0))
	require.Equal(t, "material", sourceType(false, 2))
	require.Equal(t, "both", sourceType(true, 1))
}

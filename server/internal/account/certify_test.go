package account

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// testCertKey is the AES-256 key of the tests (32 bytes).
var testCertKey = []byte("account-test-cert-detail-key-32b") // gitleaks:allow

// certKey is a well-formed certification key of userID (the shape claim signs).
func certKey(userID string) string { return "certification/" + userID + "/" + ids.NewULID() }

func fieldsOf(t *testing.T, err error) map[string]string {
	t.Helper()
	var e *yterr.Error
	require.True(t, errors.As(err, &e), "%v", err)
	out := map[string]string{}
	d, ok := e.Details.(map[string]any)
	require.True(t, ok)
	fs, ok := d["fields"].([]yterr.FieldError)
	require.True(t, ok)
	for _, f := range fs {
		out[f.Field] = f.Rule
	}
	return out
}

// TestFR_AC_2_ParseCertification (CI-B-030 (4)): type, the domain rule, 1 to 5 keys each once, detail length; every
// broken field is listed.
func TestFR_AC_2_ParseCertification(t *testing.T) {
	u := ids.NewULID()
	k1, k2 := certKey(u), certKey(u)
	in, err := ParseCertification([]byte(`{"type":"real_name","material_keys":["` + k1 + `"],"detail":"张三"}`))
	require.NoError(t, err)
	assert.Equal(t, CertInput{Type: "real_name", Keys: []string{k1}, Detail: "张三"}, in)
	in, err = ParseCertification([]byte(`{"type":"domain","domain":"health","material_keys":["` + k1 + `","` + k2 + `"]}`))
	require.NoError(t, err)
	assert.Equal(t, CertInput{Type: "domain", Domain: "health", Keys: []string{k1, k2}}, in)
	in, err = ParseCertification([]byte(`{"type":"media","domain":null,"material_keys":["` + k1 + `"],"detail":"   "}`))
	require.NoError(t, err)
	assert.Equal(t, "", in.Detail, "a blank detail is stored as NULL")
	assert.Equal(t, "", in.Domain, "null is absent")

	five := `["` + strings.Join([]string{certKey(u), certKey(u), certKey(u), certKey(u), certKey(u)}, `","`) + `"]`
	_, err = ParseCertification([]byte(`{"type":"media","material_keys":` + five + `}`))
	require.NoError(t, err)
	six := `["` + strings.Join([]string{certKey(u), certKey(u), certKey(u), certKey(u), certKey(u), certKey(u)}, `","`) + `"]`

	cases := map[string]struct {
		body   string
		fields map[string]string
	}{
		"not json":            {`[`, map[string]string{"body": "json"}},
		"no type":             {`{"material_keys":["` + k1 + `"]}`, map[string]string{"type": "enum"}},
		"bad type":            {`{"type":"vip","material_keys":["` + k1 + `"]}`, map[string]string{"type": "enum"}},
		"domain missing":      {`{"type":"domain","material_keys":["` + k1 + `"]}`, map[string]string{"domain": "required"}},
		"domain null":         {`{"type":"domain","domain":null,"material_keys":["` + k1 + `"]}`, map[string]string{"domain": "required"}},
		"domain on real_name": {`{"type":"real_name","domain":"health","material_keys":["` + k1 + `"]}`, map[string]string{"domain": "absent"}},
		"domain on media":     {`{"type":"media","domain":"finance","material_keys":["` + k1 + `"]}`, map[string]string{"domain": "absent"}},
		"unknown domain":      {`{"type":"domain","domain":"sports","material_keys":["` + k1 + `"]}`, map[string]string{"domain": "enum"}},
		"no keys":             {`{"type":"media"}`, map[string]string{"material_keys": "material_key"}},
		"empty keys":          {`{"type":"media","material_keys":[]}`, map[string]string{"material_keys": "material_key"}},
		"six keys":            {`{"type":"media","material_keys":` + six + `}`, map[string]string{"material_keys": "material_key"}},
		"key twice":           {`{"type":"media","material_keys":["` + k1 + `","` + k1 + `"]}`, map[string]string{"material_keys": "material_key"}},
		"key with space":      {`{"type":"media","material_keys":["a b"]}`, map[string]string{"material_keys": "material_key"}},
		"key with dots":       {`{"type":"media","material_keys":["certification/../x"]}`, map[string]string{"material_keys": "material_key"}},
		"key not string":      {`{"type":"media","material_keys":[1]}`, map[string]string{"material_keys": "material_key"}},
		"long detail":         {`{"type":"media","material_keys":["` + k1 + `"],"detail":"` + strings.Repeat("字", 1001) + `"}`, map[string]string{"detail": "length"}},
		"detail not string":   {`{"type":"media","material_keys":["` + k1 + `"],"detail":5}`, map[string]string{"detail": "type"}},
		"all wrong":           {`{"type":"x","material_keys":[],"detail":5}`, map[string]string{"type": "enum", "material_keys": "material_key", "detail": "type"}},
	}
	for name, tc := range cases {
		_, err := ParseCertification([]byte(tc.body))
		require.Error(t, err, name)
		assert.Equal(t, tc.fields, fieldsOf(t, err), name)
		var e *yterr.Error
		require.True(t, errors.As(err, &e))
		assert.Equal(t, 400, e.Status, name)
		assert.Equal(t, "VALIDATION_FAILED", string(e.Code), name)
	}
	_, err = ParseCertification([]byte(`{"type":"media","material_keys":["` + k1 + `"],"detail":"` + strings.Repeat("字", 1000) + `"}`))
	require.NoError(t, err, "1000 characters is the limit")
}

// TestFR_AC_2_DetailSealer (CI-B-030 (2)): version byte, random nonce, ciphertext; the same text seals differently
// each time; a wrong key, a changed byte, another row or another version does not open; errors carry no content.
func TestFR_AC_2_DetailSealer(t *testing.T) {
	_, err := NewDetailSealer([]byte("short"))
	require.ErrorIs(t, err, ErrDetailKey)
	s, err := NewDetailSealer(testCertKey)
	require.NoError(t, err)
	plain := []byte("张三 110101199001011234") // gitleaks:allow
	id := ids.NewULID()
	a, err := s.Seal(id, plain)
	require.NoError(t, err)
	b, err := s.Seal(id, plain)
	require.NoError(t, err)
	require.Equal(t, byte(1), a[0], "version byte")
	require.Len(t, a, 1+12+len(plain)+16, "version, nonce, ciphertext and tag")
	require.NotEqual(t, a, b, "a fresh nonce each time")
	require.False(t, bytes.Contains(a, plain), "no plain text in the stored value")
	got, err := s.Open(id, a)
	require.NoError(t, err)
	require.Equal(t, plain, got)

	_, err = s.Open(ids.NewULID(), a)
	require.Error(t, err, "bound to its row")
	other, err := NewDetailSealer([]byte("another-key-another-key-32-bytes")) // gitleaks:allow
	require.NoError(t, err)
	_, err = other.Open(id, a)
	require.Error(t, err, "another key")
	flipped := bytes.Clone(a)
	flipped[len(flipped)-1] ^= 1
	_, err = s.Open(id, flipped)
	require.Error(t, err, "a changed byte")
	v2 := bytes.Clone(a)
	v2[0] = 2
	_, err = s.Open(id, v2)
	require.Error(t, err, "an unknown version")
	_, err = s.Open(id, a[:10])
	require.Error(t, err)
	require.NotContains(t, err.Error(), "张三")
}

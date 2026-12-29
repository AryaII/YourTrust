package bounty

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFR_BT_8_MeanTenths: the mean of the stars in tenths, rounded half up, in integers only.
func TestFR_BT_8_MeanTenths(t *testing.T) {
	cases := []struct{ sum, n, want int64 }{
		{5, 1, 50}, {9, 2, 45}, {17, 4, 43}, {13, 3, 43}, {14, 3, 47}, {1, 1, 10}, {499, 100, 50}, {449, 100, 45},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, meanTenths(c.sum, c.n), "%d/%d", c.sum, c.n)
	}
}

// TestFR_BT_8_ParseRating: stars a bare integer 1–5; comment optional, trimmed, at most 500 characters, no control
// characters; blank or null comment = none.
func TestFR_BT_8_ParseRating(t *testing.T) {
	in, err := ParseRating([]byte(`{"stars":4,"comment":"  好  "}`))
	require.NoError(t, err)
	assert.EqualValues(t, 4, in.Stars)
	require.NotNil(t, in.Comment)
	assert.Equal(t, "好", *in.Comment)
	for _, body := range []string{`{"stars":1}`, `{"stars":5,"comment":null}`, `{"stars":5,"comment":"   "}`} {
		in, err := ParseRating([]byte(body))
		require.NoError(t, err, body)
		assert.Nil(t, in.Comment, body)
	}
	in, err = ParseRating([]byte(`{"stars":5,"comment":"` + strings.Repeat("评", 500) + `"}`))
	require.NoError(t, err)
	assert.Len(t, []rune(*in.Comment), 500)
	for _, body := range []string{`{}`, `{"stars":0}`, `{"stars":6}`, `{"stars":"5"}`, `{"stars":4.0}`, `{"stars":1e0}`,
		`{"stars":5,"comment":"` + strings.Repeat("评", 501) + `"}`,
		`{"stars":5,"comment":"` + strings.Repeat("评", 499) + `  "}`, // 501 as sent: maxLength is on the request `{"stars":5,"comment":"a\u0000"}`, `{"stars":5,"comment":[]}`,
		`[]`, `nope`} {
		_, err := ParseRating([]byte(body))
		assert.Error(t, err, body)
	}
}

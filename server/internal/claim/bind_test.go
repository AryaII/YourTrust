package claim

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
)

// TestFR_PL_5_ParseBind: url and via are required, candidate_rank is optional (1..5); the url is normalised with
// the same rules as lookupClaims, so two spellings of one page give one url_hash.
func TestFR_PL_5_ParseBind(t *testing.T) {
	a, err := ParseBind(nil, []byte(`{"url":"https://WWW.News.example.com/a/?utm_source=wx#top","via":"manual"}`))
	require.NoError(t, err)
	b, err := ParseBind(nil, []byte(`{"url":"https://news.example.com/a","via":"ai","candidate_rank":3}`))
	require.NoError(t, err)
	require.Equal(t, a.URLHash, b.URLHash)
	require.Equal(t, "https://news.example.com/a", a.URL)
	_, err = ParseBind(nil, []byte(`{"url":"https://news.example.com/a","via":"manual","candidate_rank":null}`))
	require.NoError(t, err, "a null rank is absent")

	strip := []string{"id"} // lookup.strip_params from config_params is used, not the default list
	c, err := ParseBind(strip, []byte(`{"url":"https://news.example.com/a?id=7","via":"manual"}`))
	require.NoError(t, err)
	require.Equal(t, a.URLHash, c.URLHash)
}

// TestFR_PL_5_ParseBindRefused: every invalid field is listed in details.fields with a rule (400 VALIDATION_FAILED).
func TestFR_PL_5_ParseBindRefused(t *testing.T) {
	cases := map[string]struct {
		body  string
		rules map[string]string
	}{
		"not json":       {`{`, map[string]string{"body": "json"}},
		"array":          {`[]`, map[string]string{"body": "json"}},
		"empty":          {`{}`, map[string]string{"url": "required", "via": "enum"}},
		"url not string": {`{"url":7,"via":"manual"}`, map[string]string{"url": "required"}},
		"blank url":      {`{"url":"","via":"manual"}`, map[string]string{"url": "required"}},
		"bad scheme":     {`{"url":"ftp://example.com/x","via":"manual"}`, map[string]string{"url": "scheme"}},
		"not a url":      {`{"url":"not a url","via":"manual"}`, map[string]string{"url": "url"}},
		"too long":       {`{"url":"https://example.com/` + strings.Repeat("a", lookup.MaxURLLength) + `","via":"manual"}`, map[string]string{"url": "max_length"}},
		"bad via":        {`{"url":"https://example.com/x","via":"plugin"}`, map[string]string{"via": "enum"}},
		"rank 0":         {`{"url":"https://example.com/x","via":"manual","candidate_rank":0}`, map[string]string{"candidate_rank": "range"}},
		"rank 6":         {`{"url":"https://example.com/x","via":"manual","candidate_rank":6}`, map[string]string{"candidate_rank": "range"}},
		"rank float":     {`{"url":"https://example.com/x","via":"manual","candidate_rank":1.5}`, map[string]string{"candidate_rank": "range"}},
		"rank string":    {`{"url":"https://example.com/x","via":"manual","candidate_rank":"1"}`, map[string]string{"candidate_rank": "range"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseBind(nil, []byte(tc.body))
			var ye *yterr.Error
			require.True(t, errors.As(err, &ye), "%v", err)
			require.Equal(t, http.StatusBadRequest, ye.Status)
			require.Equal(t, tc.rules, rules(t, err))
		})
	}
}

// TestFR_PL_5_E34_FoldedRule: binding to a folded claim is 409 CLAIM_FOLDED for its author and 404 for anyone else.
func TestFR_PL_5_E34_FoldedRule(t *testing.T) {
	require.NoError(t, foldedRule(false, "a", "b"))
	require.ErrorIs(t, foldedRule(true, "a", "a"), errClaimFolded)
	require.ErrorIs(t, foldedRule(true, "a", "b"), errNotFound)
}

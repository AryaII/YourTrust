package lookup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type normCase struct {
	Input      string `json:"input"`
	Note       string `json:"note"`
	Normalized string `json:"normalized"`
	URLHash    string `json:"url_hash"`
	DomainHash string `json:"domain_hash"`
	Error      string `json:"error"`
}

// TestFR_PL_1_URLNormalizeSharedCases runs every case of testdata/url_normalize.json, the file the extension, the
// web site and the server share (CI-035). createClaim (FR-CL-2) uses the same function for source_url.
func TestFR_PL_1_URLNormalizeSharedCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "url_normalize.json"))
	require.NoError(t, err)
	var f struct {
		Cases []normCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	require.NotEmpty(t, f.Cases)
	for _, c := range f.Cases {
		got, err := NormalizeURL(c.Input, nil)
		if c.Error != "" {
			require.Error(t, err, c.Note)
			require.Equal(t, c.Error, err.Error(), c.Note)
			continue
		}
		require.NoError(t, err, c.Note)
		require.Equal(t, c.Normalized, got.URL, c.Note)
		require.Equal(t, c.URLHash, got.URLHash, c.Note)
		require.Equal(t, c.DomainHash, got.DomainHash, c.Note)

		again, err := NormalizeURL(got.URL, nil) // idempotent: normalising twice changes nothing
		require.NoError(t, err, c.Note)
		require.Equal(t, got, again, c.Note)
	}
}

// TestFR_PL_1_URLNormalizeWHATWG covers inputs the shared file does not have, with the result the browser's WHATWG
// parser (`new URL`, used by the extension and the web site) gives before rules 3, 7 and 8 apply. Proposed for the
// shared file in CI-B-002.
func TestFR_PL_1_URLNormalizeWHATWG(t *testing.T) {
	for in, want := range map[string]string{
		"https://my_host.example.com/x":         "https://my_host.example.com/x", // underscore: no STD3 rules
		"https://ab--cd.example.com/":           "https://ab--cd.example.com",    // CheckHyphens=false
		"https://example.com/a|b^c":             "https://example.com/a|b%5Ec",   // | stays, ^ is in the path percent-encode set
		"https://example.com/a%zz":              "https://example.com/a%zz",      // stray % kept
		`https://example.com\a\b`:               "https://example.com/a/b",       // \ is a separator in special URLs
		"https://example.com/a/./b/../c":        "https://example.com/a/c",
		"https://example.com/a/%2e%2E/b":        "https://example.com/b",
		"https://example.com/a/..":              "https://example.com",
		"https://example.com/a b/\"x\"/{y}":     "https://example.com/a%20b/%22x%22/%7By%7D",
		"https://example.com/a?q=中 文&k='v'":     "https://example.com/a?k=%27v%27&q=%E4%B8%AD%20%E6%96%87",
		"https:example.com/a":                   "https://example.com/a", // special authority ignores missing slashes
		"https:///example.com/a":                "https://example.com/a",
		"https://EX%41MPLE.com/":                "https://example.com", // host percent-decoded, then lower-cased
		"https://exa\tmple.com/a\n":             "https://example.com/a",
		"http://0x7f.1/":                        "http://127.0.0.1",
		"http://3232235777/":                    "http://192.168.1.1",
		"https://[0:0:0:0:0:ffff:1.2.3.4]:443/": "https://[::ffff:102:304]",
		"https://[2001:DB8:0:0:1:0:0:1]/":       "https://[2001:db8::1:0:0:1]",
		"https://example.com:0443/a":            "https://example.com/a",
		"https://example.com:/a":                "https://example.com/a",
		"https://a@b@example.com/":              "https://example.com",
		"\x00 https://example.com/a \x1f":       "https://example.com/a",
	} {
		got, err := NormalizeURL(in, nil)
		require.NoError(t, err, "%q", in)
		require.Equal(t, want, got.URL, "%q", in)
	}
	for in, want := range map[string]error{
		"https://":                   ErrInvalidURL,
		"https://www./a":             ErrInvalidURL, // rule 3 leaves no host
		"https://exa mple.com":       ErrInvalidURL,
		"https://exa<mple.com":       ErrInvalidURL,
		"https://example.com:99999/": ErrInvalidURL,
		"https://example.com:8a/":    ErrInvalidURL,
		"https://[::1":               ErrInvalidURL,
		"https://1.2.3.4.5/":         ErrInvalidURL,
		"https://999.1.1.1/":         ErrInvalidURL,
		"https://\xff.com":           ErrInvalidURL,
		"1https://example.com":       ErrInvalidURL,
		"mailto:a@b.c":               ErrUnsupportedScheme,
		"HTTP2://example.com":        ErrUnsupportedScheme,
	} {
		_, err := NormalizeURL(in, nil)
		require.True(t, errors.Is(err, want), "%q: got %v, want %v", in, err, want)
	}
}

func TestFR_PL_1_URLNormalizeStripList(t *testing.T) {
	// the strip list comes from config_params; utm_* is always removed
	n, err := NormalizeURL("https://example.com/a?ref=x&id=1&utm_x=2", []string{"REF"})
	require.NoError(t, err)
	require.Equal(t, "https://example.com/a?id=1", n.URL)
}

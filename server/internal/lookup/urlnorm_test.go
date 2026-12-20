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

func TestFR_PL_1_URLNormalizeEdges(t *testing.T) {
	for in, want := range map[string]error{
		"https://":             ErrInvalidURL,
		"https:example.com":    ErrInvalidURL,
		"https://www./a":       ErrInvalidURL,
		"https://[::1]:443/a":  nil,
		"mailto:a@b.c":         ErrUnsupportedScheme,
		"https://exa mple.com": ErrInvalidURL,
		"https://\xff.com":     ErrInvalidURL,
	} {
		_, err := NormalizeURL(in, nil)
		if want == nil {
			require.NoError(t, err, in)
			continue
		}
		require.True(t, errors.Is(err, want), "%q: got %v, want %v", in, err, want)
	}
	n, err := NormalizeURL("https://[::1]:443/a?id=1", nil)
	require.NoError(t, err)
	require.Equal(t, "https://[::1]/a?id=1", n.URL)

	// the strip list comes from config_params; utm_* is always removed
	n, err = NormalizeURL("https://example.com/a?ref=x&id=1&utm_x=2", []string{"REF"})
	require.NoError(t, err)
	require.Equal(t, "https://example.com/a?id=1", n.URL)
}

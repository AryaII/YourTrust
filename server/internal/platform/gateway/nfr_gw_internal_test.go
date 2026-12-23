package gateway

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestNfrGw_InternalAPINeverRouted (api/internal.openapi.yaml "the edge returns 404 for /internal/", CI-B-012 (2)):
// every path of the internal contract, and anything else under /internal/, ends in one `^~ /internal/` location that
// answers 404 with the standard NOT_FOUND body itself and has no upstream. `^~` matters: without it a regex location
// (the auth or admin ones) would be tried first.
func TestNfrGw_InternalAPINeverRouted(t *testing.T) {
	g := loadGateway(t)
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join(repoRoot(t), "api", "internal.openapi.yaml"))
	require.NoError(t, err)
	param := regexp.MustCompile(`\{[^}]+\}`)

	uris := []string{"/internal/", "/internal/anything", "/internal/ai/unknown"}
	for path := range doc.Paths.Map() {
		require.True(t, strings.HasPrefix(path, "/internal/"), path)
		uris = append(uris, param.ReplaceAllString(path, sampleID))
	}
	require.GreaterOrEqual(t, len(uris), 5, "internal contract paths")

	for _, uri := range uris {
		loc := g.resolve(t, uri)
		require.Equal(t, []string{"^~", "/internal/"}, loc.args, uri)
		require.Empty(t, loc.all("proxy_pass"), uri)
		ret := args1(loc, "return")
		require.Len(t, ret, 1, uri)
		require.Equal(t, strconv.Itoa(yterr.ErrNotFound.Status), ret[0][0])

		var body struct {
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			RequestID string         `json:"request_id"`
			Details   map[string]any `json:"details"`
		}
		raw := strings.ReplaceAll(ret[0][1], "$yt_request_id", sampleID)
		require.NoError(t, json.Unmarshal([]byte(raw), &body), raw)
		require.Equal(t, string(oapi.NOTFOUND), body.Code)
		require.Equal(t, yterr.ErrNotFound.Code, oapi.NOTFOUND)
		require.Equal(t, yterr.ErrNotFound.Message, body.Message)
		require.Equal(t, sampleID, body.RequestID)
		require.NotNil(t, body.Details)
		require.Equal(t, [][]string{{"application/json; charset=utf-8"}}, args1(loc, "default_type"))
		require.Equal(t, [][]string{{"X-Request-ID", "$yt_request_id", "always"}}, args1(loc, "add_header"))
	}

	// the server mounts the internal routes under that prefix (cmd/api/internal_api.go)
	require.Contains(t, readRepoFile(t, "server", "cmd", "api", "internal_api.go"), `e.Group("/internal/ai"`)
	// a public path that merely starts with the word is not caught
	require.Equal(t, [][]string{{"http://yt_web"}}, args1(g.resolve(t, "/internalx"), "proxy_pass"))
}

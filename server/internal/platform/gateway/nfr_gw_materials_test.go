package gateway

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// materialsPrefix is the path of the compose materials bucket at the edge: claim.MaterialsBucket with no namespace.
const materialsPrefix = "/yt-materials/"

func isMaterialsLocation(loc *directive) bool {
	return len(loc.args) == 2 && loc.args[0] == "^~" && loc.args[1] == materialsPrefix
}

// TestNfrGw_MaterialsBucketProxied (integration finding 1, CI-B-006 (4)): presigned material links are signed for
// YT_MINIO_PUBLIC_URL, the edge, and the edge passes them to MinIO unchanged. Checked here: one `^~` location takes
// every path of the bucket; proxy_pass has no URI part (the request line goes on as the client sent it, path and
// query with the signature); Host is the client's Host header with its port (SigV4 signs it); GET, HEAD and PUT only;
// 12m bodies, streamed; the per-address zone and no other; the http-level forwarding headers are all repeated; no log
// writes the query string (it holds the signature). `make smoke` proves MinIO answers there.
func TestNfrGw_MaterialsBucketProxied(t *testing.T) {
	g := loadGateway(t)

	// the bucket name the edge routes is the one compose creates and the server signs for
	require.Contains(t, readRepoFile(t, "server", "internal", "claim", "objstore.go"), `MaterialsBucket = "yt-materials"`)
	require.Contains(t, readRepoFile(t, "docker-compose.yml"), `"local/yt-materials"`)

	const ulid = sampleID
	for _, uri := range []string{
		materialsPrefix, materialsPrefix + "evidence/" + ulid + "/" + ulid,
		// paths that the regex locations would otherwise like must still land here (`^~`)
		materialsPrefix + "api/v1/auth/login", materialsPrefix + "admin/api/v1/auth/login",
	} {
		loc := g.resolve(t, uri)
		require.True(t, isMaterialsLocation(loc), "%s -> %s", uri, loc)
	}
	// neighbours are not the bucket
	for _, uri := range []string{"/yt-materials", "/yt-materialsx/a", "/a1-yt-materials/evidence/x"} {
		require.False(t, isMaterialsLocation(g.resolve(t, uri)), uri)
	}

	var loc *directive
	for _, l := range g.tls.all("location") {
		if isMaterialsLocation(l) {
			require.Nil(t, loc, "two materials locations")
			loc = l
		}
	}
	require.NotNil(t, loc)

	// upstream: MinIO's S3 port, and no URI part on proxy_pass (a URI part would rewrite the path, breaking SigV4)
	require.Equal(t, [][]string{{"http://yt_minio"}}, args1(loc, "proxy_pass"))
	var minio []string
	for _, u := range g.http.all("upstream") {
		if u.args[0] == "yt_minio" {
			for _, s := range u.all("server") {
				minio = append(minio, s.args[0])
			}
		}
	}
	require.Equal(t, []string{"minio:9000"}, minio)

	// rate limit: the per-address zone only
	require.Equal(t, []string{"yt_ip"}, zones(loc))
	require.Equal(t, [][]string{{"zone=yt_ip", "burst=100", "nodelay"}}, args1(loc, "limit_req"))

	// methods: GET (Nginx adds HEAD to it) and PUT; everything else denied
	le := loc.all("limit_except")
	require.Len(t, le, 1)
	methods := append([]string(nil), le[0].args...)
	sort.Strings(methods)
	require.Equal(t, []string{"GET", "PUT"}, methods)
	require.Len(t, le[0].block, 1)
	require.Equal(t, "deny", le[0].block[0].name)
	require.Equal(t, []string{"all"}, le[0].block[0].args)

	// bodies
	require.Equal(t, [][]string{{"12m"}}, args1(loc, "client_max_body_size"))
	require.Equal(t, [][]string{{"off"}}, args1(loc, "proxy_request_buffering"))
	require.Equal(t, [][]string{{"off"}}, args1(loc, "gzip"))
	require.Empty(t, loc.all("proxy_intercept_errors"), "MinIO's own S3 errors pass through")
	require.Empty(t, loc.all("rewrite"))
	require.Empty(t, loc.all("return"))

	// headers: Host as the browser sent it; every http-level header repeated with the same value (a location with
	// its own proxy_set_header inherits none of them)
	got := map[string]string{}
	for _, a := range args1(loc, "proxy_set_header") {
		require.NotContains(t, got, a[0], "duplicate %s", a[0])
		got[a[0]] = strings.Join(a[1:], " ")
	}
	require.Equal(t, "$http_host", got["Host"])
	for _, a := range args1(g.http, "proxy_set_header") {
		if a[0] == "Host" {
			continue
		}
		require.Equal(t, strings.Join(a[1:], " "), got[a[0]], "proxy_set_header %s", a[0])
	}
	require.Len(t, got, len(args1(g.http, "proxy_set_header")))

	// the signature (X-Amz-Signature, X-Amz-Credential in the query) is never logged. The error log writes the whole
	// request line on a rate-limit hit (warn) or an upstream failure (error): only crit is logged here, and the
	// http-level levels stay below it. The access log writes the path, never the query string.
	require.Equal(t, [][]string{{"/dev/stderr", "crit"}}, args1(loc, "error_log"))
	require.Equal(t, [][]string{{"warn"}}, args1(g.http, "limit_req_log_level"))
	formats := args1(g.http, "log_format")
	require.NotEmpty(t, formats)
	for _, f := range formats {
		joined := strings.Join(f, " ")
		require.NotRegexp(t, regexp.MustCompile(`\$(request_uri|args|query_string|arg_|request\b)`), joined)
	}

	// make smoke asks the running edge for the bucket and wants MinIO's XML, not the web app
	require.Contains(t, readRepoFile(t, "infra", "smoke.sh"), `"$GW/yt-materials/"`)
}

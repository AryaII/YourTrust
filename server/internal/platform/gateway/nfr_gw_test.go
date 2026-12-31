package gateway

// NFR-GW (PRD 9 网关: 反向代理、静态资源、限流 429、HTTPS 终结; architecture §4). These tests read
// infra/nginx/nginx.conf and the files it must agree with; `make smoke` (CI compose-smoke) proves the running
// gateway: /healthz over HTTPS, http->https redirect, the 429 body and the admin allow list.

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

const sampleID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

// loginPaths are the password attempts: under the strict zone yt_login.
var loginPaths = map[string]bool{
	"/api/v1/auth/login": true, "/api/v1/auth/register": true,
	"/admin/api/v1/auth/login": true, "/admin/api/v1/auth/verify-2fa": true,
}

// tokenPaths are the paths whose answer carries tokens: Nginx must not compress them. refreshToken is one of them
// without being a password attempt, so it is under the guest zone and not under yt_login (owner, 2026-12-31).
var tokenPaths = map[string]bool{
	"/api/v1/auth/login": true, "/api/v1/auth/register": true, "/api/v1/auth/refresh": true,
	"/admin/api/v1/auth/login": true, "/admin/api/v1/auth/verify-2fa": true,
}

// seededLimit finds the one config_params row that seeds key, in any up-migration (0002 seeds most limits, 0005
// seeds ratelimit.ip_per_minute). A key seeded twice, or changed by a later UPDATE, fails here so the test is updated.
func seededLimit(t *testing.T, key string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot(t), "db", "migrations", "*.up.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	seed := regexp.MustCompile(`'` + regexp.QuoteMeta(key) + `',\s*'(\d+)'::jsonb`)
	var found []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, m := range seed.FindAllStringSubmatch(string(b), -1) {
			found = append(found, m[1])
		}
		// a later statement that touches this key with UPDATE (plain, or INSERT ... ON CONFLICT DO UPDATE) would make
		// the seed above stale; statements about other keys are not this test's business
		for _, stmt := range strings.Split(string(b), ";") {
			if strings.Contains(stmt, "'"+key+"'") {
				require.NotRegexp(t, `(?i)\bupdate\b`, stmt, "%s changes %s: teach seededLimit", f, key)
			}
		}
	}
	require.Len(t, found, 1, "config_params %s must be seeded exactly once", key)
	n, err := strconv.Atoi(found[0])
	require.NoError(t, err)
	return n
}

// TestNfrGw_RateLimitZones: the four IP zones exist with the seeded rates, and a limit answers 429.
func TestNfrGw_RateLimitZones(t *testing.T) {
	g := loadGateway(t)

	loginPerMin := regexp.MustCompile(`IP limit (\d+)/min`).FindStringSubmatch(readRepoFile(t, "docs", "conventions.md"))
	require.NotNil(t, loginPerMin, "docs/conventions.md §7 no longer states the login IP limit")
	want := map[string]struct{ key, rate string }{
		"yt_guest":  {"$yt_guest_key", strconv.Itoa(seededLimit(t, "ratelimit.guest_per_ip_per_minute")) + "r/m"},
		"yt_events": {"$binary_remote_addr", strconv.Itoa(seededLimit(t, "ratelimit.events_per_ip_per_minute")) + "r/m"},
		"yt_login":  {"$binary_remote_addr", loginPerMin[1] + "r/m"},
		"yt_ip":     {"$binary_remote_addr", strconv.Itoa(seededLimit(t, "ratelimit.ip_per_minute")) + "r/m"},
	}
	got := map[string]struct{ key, rate string }{}
	for _, a := range args1(g.http, "limit_req_zone") {
		require.Len(t, a, 3, "limit_req_zone %v", a)
		name := strings.SplitN(strings.TrimPrefix(a[1], "zone="), ":", 2)[0]
		got[name] = struct{ key, rate string }{a[0], strings.TrimPrefix(a[2], "rate=")}
	}
	require.Equal(t, want, got)

	require.Equal(t, [][]string{{"429"}}, args1(g.http, "limit_req_status"))

	// guests (no Authorization header) are keyed by IP; a request with a token has an empty key = not limited here
	var guestMap *directive
	for _, m := range g.http.all("map") {
		if len(m.args) == 2 && m.args[1] == "$yt_guest_key" {
			guestMap = m
		}
	}
	require.NotNil(t, guestMap)
	require.Equal(t, "$http_authorization", guestMap.args[0])
	entries := map[string]string{}
	for _, e := range guestMap.block {
		entries[e.name] = strings.Join(e.args, " ")
	}
	require.Equal(t, map[string]string{"": "$binary_remote_addr", "default": ""}, entries)
}

// TestNfrGw_EveryRequestUnderIPZone (CI-A-009 (2a)): the coarse per-address zone covers every request that reaches
// an upstream, API or static site, with or without a token. Nginx copies limit_req into a location only when the
// location sets none, so a server-level line would silently miss every location with its own zone: each proxying
// location must name yt_ip itself, and nothing may rely on inheritance.
func TestNfrGw_EveryRequestUnderIPZone(t *testing.T) {
	g := loadGateway(t)

	// keyed on the client address alone: a forged or real Authorization header changes nothing here (unlike yt_guest)
	var ipZone []string
	for _, a := range args1(g.http, "limit_req_zone") {
		if strings.HasPrefix(a[1], "zone=yt_ip:") {
			ipZone = a
		}
	}
	require.NotNil(t, ipZone, "limit_req_zone yt_ip")
	require.Equal(t, "$binary_remote_addr", ipZone[0])
	require.Equal(t, strconv.Itoa(seededLimit(t, "ratelimit.ip_per_minute"))+"r/m", strings.TrimPrefix(ipZone[2], "rate="))

	require.Empty(t, g.http.all("limit_req"), "no inherited limit_req at http level")
	servers := g.http.all("server")
	require.NotEmpty(t, servers)
	proxied := 0
	for _, srv := range servers {
		require.Empty(t, srv.all("limit_req"), "no inherited limit_req at server level: name the zones per location")
		require.Empty(t, srv.all("proxy_pass"), "a server-level proxy_pass would bypass the per-location zones")
		for _, loc := range srv.all("location") {
			if len(loc.all("proxy_pass")) == 0 {
				// answered by Nginx itself (`return` runs before limit_req): nothing reaches an upstream
				require.Len(t, loc.all("return"), 1, "%s neither proxies nor returns", loc)
				continue
			}
			proxied++
			var ip [][]string
			for _, a := range args1(loc, "limit_req") {
				if a[0] == "zone=yt_ip" {
					ip = append(ip, a)
				}
			}
			require.Equal(t, [][]string{{"zone=yt_ip", "burst=100", "nodelay"}}, ip, "%s", loc)
		}
	}
	require.GreaterOrEqual(t, proxied, 11, "proxying locations")

	// the same through location matching, for the routes a browser and the extension actually hit
	for _, uri := range []string{"/", "/claims/" + sampleID, "/assets/index.js", "/admin", "/admin/tickets",
		"/healthz", "/readyz", "/api/v1/events", "/api/v1/auth/login", "/api/v1/me", "/api/v2/anything",
		"/admin/api/v1/me", "/admin/api/v1/auth/verify-2fa", "/mock-gateway/topup/" + sampleID} {
		require.Contains(t, zones(g.resolve(t, uri)), "yt_ip", uri)
	}
}

// TestNfrGw_EveryAPIRouteIsProxiedAndLimited resolves every OpenAPI path like Nginx does: it must reach the API
// upstream, under the right rate-limit zones, and the admin paths behind the allow list.
func TestNfrGw_EveryAPIRouteIsProxiedAndLimited(t *testing.T) {
	g := loadGateway(t)
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join(repoRoot(t), "api", "openapi.yaml"))
	require.NoError(t, err)
	param := regexp.MustCompile(`\{[^}]+\}`)

	n := 0
	for path := range doc.Paths.Map() {
		uri := param.ReplaceAllString(path, sampleID)
		loc := g.resolve(t, uri)
		require.Equal(t, [][]string{{"http://yt_api"}}, args1(loc, "proxy_pass"), "%s -> %s", path, loc)

		var wantZones []string
		switch {
		case path == "/api/v1/events":
			wantZones = []string{"yt_events", "yt_guest", "yt_ip"}
		case loginPaths[path]:
			wantZones = []string{"yt_ip", "yt_login"}
		default:
			wantZones = []string{"yt_guest", "yt_ip"}
		}
		require.Equal(t, wantZones, zones(loc), "%s -> %s", path, loc)

		isAdmin := strings.HasPrefix(path, "/admin/")
		require.Equal(t, isAdmin, len(loc.all("deny")) > 0, "%s -> %s: admin allow list", path, loc)
		n++
	}
	require.Greater(t, n, 80, "OpenAPI paths")

	// every login-type path is in the contract (a renamed path would silently fall back to the guest zone)
	for p := range loginPaths {
		require.NotNil(t, doc.Paths.Value(p), p)
	}
	// unknown API paths are still limited and reach the server (which answers 404 in the standard body)
	require.Equal(t, []string{"yt_guest", "yt_ip"}, zones(g.resolve(t, "/api/v2/anything")))
}

// TestNfrGw_MockGatewayReachesAPI (CI-C-004 (1)): the mock payment page and its pay action reach the API server
// under the guest limit, at the path the server's default pay_url uses; nothing else under that name moves.
func TestNfrGw_MockGatewayReachesAPI(t *testing.T) {
	g := loadGateway(t)
	require.Contains(t, readRepoFile(t, "server", "internal", "platform", "config", "config.go"),
		`DefaultMockGatewayURL = "/mock-gateway/topup"`, "default pay_url base and page route")
	require.Contains(t, readRepoFile(t, "server", "internal", "ledger", "mock_gateway.go"),
		`action="/mock-gateway/topup/{{.ID}}/pay"`, "the page's form posts under the same prefix")
	for _, uri := range []string{"/mock-gateway/topup/" + sampleID, "/mock-gateway/topup/" + sampleID + "/pay"} {
		loc := g.resolve(t, uri)
		require.Equal(t, [][]string{{"http://yt_api"}}, args1(loc, "proxy_pass"), uri)
		require.Equal(t, []string{"yt_guest", "yt_ip"}, zones(loc), uri)
		require.Empty(t, loc.all("deny"), uri)
	}
	require.Equal(t, [][]string{{"http://yt_web"}}, args1(g.resolve(t, "/mock-gatewayx"), "proxy_pass"))
}

// TestNfrGw_ErrorBodies: what Nginx answers itself (429, 403, 502-504) is the standard error body with the
// platform wording, so clients handle it like a server error.
func TestNfrGw_ErrorBodies(t *testing.T) {
	g := loadGateway(t)

	pages := map[string]string{}
	for _, a := range args1(g.tls, "error_page") {
		target := a[len(a)-1]
		require.Equal(t, "=", a[len(a)-2], "error_page %v must use `=` so the named location sets the status", a)
		for _, code := range a[:len(a)-2] {
			pages[code] = target
		}
	}
	require.Equal(t, map[string]string{"429": "@yt_rate_limited", "403": "@yt_forbidden",
		"502": "@yt_unavailable", "503": "@yt_unavailable", "504": "@yt_unavailable"}, pages)

	cases := []struct {
		loc        string
		want       *yterr.Error
		code       oapi.ErrorCode
		retryAfter bool
	}{
		{"yt_rate_limited", yterr.ErrRateLimited, oapi.RATELIMITED, true},
		{"yt_forbidden", yterr.ErrForbidden, oapi.FORBIDDEN, false},
		{"yt_unavailable", yterr.ErrUnavailable, oapi.SERVICEUNAVAILABLE, true},
	}
	for _, c := range cases {
		t.Run(c.loc, func(t *testing.T) {
			loc := g.named(t, c.loc)
			ret := args1(loc, "return")
			require.Len(t, ret, 1)
			require.Equal(t, strconv.Itoa(c.want.Status), ret[0][0])
			require.Equal(t, [][]string{{"application/json; charset=utf-8"}}, args1(loc, "default_type"))

			var body struct {
				Code      string         `json:"code"`
				Message   string         `json:"message"`
				RequestID string         `json:"request_id"`
				Details   map[string]any `json:"details"`
			}
			raw := strings.ReplaceAll(ret[0][1], "$yt_request_id", sampleID)
			require.NoError(t, json.Unmarshal([]byte(raw), &body), raw)
			require.Equal(t, string(c.code), body.Code)
			require.Equal(t, c.want.Code, c.code)
			require.Equal(t, c.want.Message, body.Message)
			require.Equal(t, sampleID, body.RequestID)
			require.NotNil(t, body.Details)

			headers := map[string]bool{}
			for _, a := range args1(loc, "add_header") {
				require.Equal(t, "always", a[len(a)-1], "add_header %v needs `always` on an error status", a)
				headers[a[0]] = true
			}
			// add_header in a location replaces the server's, so the request id must be repeated here
			require.True(t, headers["X-Request-ID"], "X-Request-ID")
			require.Equal(t, c.retryAfter, headers["Retry-After"], "Retry-After")
		})
	}

	// a location that sets its own error_page loses the server's: it must map again what it can produce
	for _, loc := range g.tls.all("location") {
		own := map[string]bool{}
		for _, a := range args1(loc, "error_page") {
			for _, code := range a[:len(a)-2] {
				own[code] = true
			}
		}
		if len(own) == 0 {
			continue
		}
		if len(loc.all("limit_req")) > 0 {
			require.True(t, own["429"], "%s: limit_req without its 429 page", loc)
		}
		if len(loc.all("deny")) > 0 {
			require.True(t, own["403"], "%s: deny without its 403 page", loc)
		}
		require.True(t, own["502"] && own["504"], "%s: no page for an unreachable upstream", loc)
	}
	// the upstream's own 403/503 (ACCOUNT_BANNED, /readyz) must pass through unchanged
	for _, d := range append([]*directive{g.http, g.tls}, g.tls.all("location")...) {
		require.Empty(t, d.all("proxy_intercept_errors"), "%s", d)
	}
}

// TestNfrGw_AdminAllowList: admin API and console pages only from loopback or private networks (architecture §4).
func TestNfrGw_AdminAllowList(t *testing.T) {
	g := loadGateway(t)

	var lists [][]string
	for _, uri := range []string{"/admin", "/admin/", "/admin/tickets", "/admin/api/v1/me",
		"/admin/api/v1/auth/login", "/admin/api/v1/auth/verify-2fa", "/admin/api/v1/tickets/" + sampleID + "/claim"} {
		loc := g.resolve(t, uri)
		require.Equal(t, [][]string{{"all"}}, args1(loc, "deny"), "%s -> %s", uri, loc)
		require.Equal(t, "deny", loc.block[len(loc.all("allow"))].name, "%s: deny all must follow the allow lines", loc)
		var allow []string
		for _, a := range args1(loc, "allow") {
			require.Len(t, a, 1)
			allow = append(allow, a[0])
		}
		lists = append(lists, allow)
	}
	for _, l := range lists[1:] {
		require.Equal(t, lists[0], l, "the admin locations must carry the same allow list")
	}
	require.NotEmpty(t, lists[0])
	for _, cidr := range lists[0] {
		if !strings.Contains(cidr, "/") {
			cidr += map[bool]string{true: "/128", false: "/32"}[strings.Contains(cidr, ":")]
		}
		p, err := netip.ParsePrefix(cidr)
		require.NoError(t, err, cidr)
		a := p.Masked().Addr()
		require.True(t, a.IsLoopback() || a.IsPrivate(), "%s is not loopback or private", cidr)
	}
	// user-facing routes stay open
	for _, uri := range []string{"/", "/claims/" + sampleID, "/api/v1/claims/hot", "/api/v1/auth/login", "/admin-foo"} {
		require.Empty(t, g.resolve(t, uri).all("deny"), uri)
	}
}

// TestNfrGw_TLSTermination: HTTPS on 443 with TLS 1.2/1.3 only, port 80 redirects, and the certificate paths agree
// with docker-compose.yml and gen-cert.sh.
func TestNfrGw_TLSTermination(t *testing.T) {
	g := loadGateway(t)

	require.Equal(t, [][]string{{"on"}}, args1(g.tls, "http2"))
	require.Equal(t, [][]string{{"TLSv1.2", "TLSv1.3"}}, args1(g.tls, "ssl_protocols"))
	require.Equal(t, [][]string{{"/etc/nginx/certs/localhost.crt"}}, args1(g.tls, "ssl_certificate"))
	require.Equal(t, [][]string{{"/etc/nginx/certs/localhost.key"}}, args1(g.tls, "ssl_certificate_key"))

	plain := g.serverListening(t, "80")
	require.Equal(t, [][]string{{"301", "https://$host$request_uri"}}, args1(plain, "return"))
	require.Empty(t, plain.all("location"), "port 80 must not serve anything")

	compose := readRepoFile(t, "docker-compose.yml")
	require.Contains(t, compose, "./.data/nginx-certs:/etc/nginx/certs:ro")
	// integration finding 3: directory mount (git replaces the file; a single-file mount keeps the old inode), the
	// main config named with -c, and the config hash as a label so `make up` recreates Nginx when it changed
	require.Contains(t, compose, "./infra/nginx:/etc/nginx/yt:ro")
	require.NotContains(t, compose, "./infra/nginx/nginx.conf:")
	require.Contains(t, compose, `command: ["nginx", "-c", "/etc/nginx/yt/nginx.conf", "-g", "daemon off;"]`)
	require.Contains(t, compose, `yt.nginx-conf-sha256: "${YT_NGINX_CONF_SHA256:-unset}"`)
	require.Regexp(t, `(?m)^export YT_NGINX_CONF_SHA256 := \$\(shell sha256sum infra/nginx/nginx\.conf `,
		readRepoFile(t, "Makefile"))
	require.Contains(t, readRepoFile(t, "infra", "nginx", "gen-cert.sh"), `DIR="${1:-.data/nginx-certs}"`)

	health := g.serverListening(t, "8088")
	require.Equal(t, [][]string{{"200", `ok\n`}}, args1(g.resolve2(t, health, "/nginx-health"), "return"))
	require.Contains(t, compose, "http://127.0.0.1:8088/nginx-health")
}

// resolve2 finds an exact location in another server block (the health server has only one).
func (g gw) resolve2(t *testing.T, server *directive, uri string) *directive {
	t.Helper()
	for _, l := range server.all("location") {
		if len(l.args) == 2 && l.args[0] == "=" && l.args[1] == uri {
			return l
		}
	}
	t.Fatalf("no location = %s", uri)
	return nil
}

// TestNfrGw_GenCertMakesUsableCertificate runs infra/nginx/gen-cert.sh into a temporary folder.
func TestNfrGw_GenCertMakesUsableCertificate(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed; compose-smoke runs gen-cert.sh through `make up`")
	}
	dir := t.TempDir()
	script := filepath.Join(repoRoot(t), "infra", "nginx", "gen-cert.sh")
	out, err := exec.Command("bash", script, dir).CombinedOutput()
	require.NoError(t, err, string(out))

	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "localhost.crt"), filepath.Join(dir, "localhost.key"))
	require.NoError(t, err, "certificate and key do not match")
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	require.Contains(t, cert.DNSNames, "localhost")
	require.True(t, func() bool {
		for _, ip := range cert.IPAddresses {
			if ip.Equal(net.IPv4(127, 0, 0, 1)) {
				return true
			}
		}
		return false
	}(), "IP SAN 127.0.0.1")
	require.True(t, cert.NotAfter.After(time.Now().AddDate(1, 0, 0)), "valid for at least a year")
	require.NoError(t, cert.VerifyHostname("localhost"))

	pemBytes, err := os.ReadFile(filepath.Join(dir, "localhost.crt"))
	require.NoError(t, err)
	blk, _ := pem.Decode(pemBytes)
	require.Equal(t, "CERTIFICATE", blk.Type)

	// a second run keeps the existing pair (`make up` calls it every time)
	out, err = exec.Command("bash", script, dir).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "exists")
	again, err := tls.LoadX509KeyPair(filepath.Join(dir, "localhost.crt"), filepath.Join(dir, "localhost.key"))
	require.NoError(t, err)
	require.Equal(t, pair.Certificate[0], again.Certificate[0])
}

// TestNfrGw_UpstreamsAndStatic: the upstreams are the compose services on their ports, `/` serves the static
// site through `web`, and ai-service is never exposed (architecture §4).
func TestNfrGw_UpstreamsAndStatic(t *testing.T) {
	g := loadGateway(t)
	ups := map[string][]string{}
	for _, u := range g.http.all("upstream") {
		for _, s := range u.all("server") {
			ups[u.args[0]] = append(ups[u.args[0]], s.args[0])
		}
	}
	require.Equal(t, map[string][]string{"yt_api": {"server:8080"}, "yt_web": {"web:80"}, "yt_minio": {"minio:9000"}}, ups)

	compose := readRepoFile(t, "docker-compose.yml")
	serverBlock := regexp.MustCompile(`(?ms)^  server:\n(.*?)^  \S`).FindStringSubmatch(compose)
	require.NotNil(t, serverBlock, "compose service `server`")
	require.Contains(t, serverBlock[1], `YT_HTTP_ADDR: ":8080"`)
	require.Regexp(t, `(?m)^  web:\n`, compose)
	require.Regexp(t, `(?m)^\s*listen 80;`, readRepoFile(t, "web", "nginx-static.conf"))
	require.Contains(t, readRepoFile(t, "web", "nginx-static.conf"), "try_files $uri /index.html;", "SPA fallback")

	for _, uri := range []string{"/", "/claims/" + sampleID, "/assets/index.js", "/admin/tickets"} {
		require.Equal(t, [][]string{{"http://yt_web"}}, args1(g.resolve(t, uri), "proxy_pass"), uri)
	}
	conf := readRepoFile(t, "infra", "nginx", "nginx.conf")
	require.NotContains(t, conf, "ai-service")
	require.NotContains(t, conf, ":8000")
}

// TestNfrGw_ProxyHeadersTimeoutsGzip: request id, forwarding, timeouts, no retry of a POST, compression.
func TestNfrGw_ProxyHeadersTimeoutsGzip(t *testing.T) {
	g := loadGateway(t)

	hdr := map[string]string{}
	for _, a := range args1(g.http, "proxy_set_header") {
		hdr[a[0]] = strings.Join(a[1:], " ")
	}
	require.Equal(t, "$yt_request_id", hdr["X-Request-ID"])
	require.Equal(t, "$remote_addr", hdr["X-Forwarded-For"], "the edge must not pass on a client-sent X-Forwarded-For")
	require.Equal(t, "$remote_addr", hdr["X-Real-IP"])
	require.Equal(t, "$scheme", hdr["X-Forwarded-Proto"])
	for _, loc := range g.tls.all("location") {
		if isMaterialsLocation(loc) { // repeats every one of them, Host aside (TestNfrGw_MaterialsBucketProxied)
			continue
		}
		require.Empty(t, loc.all("proxy_set_header"), "%s would drop the http-level proxy headers", loc)
	}
	require.Contains(t, args1(g.tls, "add_header"), []string{"X-Request-ID", "$yt_request_id", "always"})
	// the server sets X-Request-Id as well (httpx.RequestID): without this a proxied response carries it twice
	require.Contains(t, args1(g.http, "proxy_hide_header"), []string{"X-Request-Id"})

	var idMap *directive
	for _, m := range g.http.all("map") {
		if len(m.args) == 2 && m.args[1] == "$yt_request_id" {
			idMap = m
		}
	}
	require.NotNil(t, idMap)
	re := regexp.MustCompile(strings.TrimPrefix(idMap.block[0].name, "~"))
	require.True(t, re.MatchString(sampleID))
	for _, bad := range []string{"short", "has space in it", strings.Repeat("a", 65), "id\"injected"} {
		require.False(t, re.MatchString(bad), bad)
	}

	for _, k := range []string{"proxy_connect_timeout", "proxy_read_timeout", "proxy_send_timeout"} {
		require.Len(t, args1(g.http, k), 1, k)
	}
	next := args1(g.http, "proxy_next_upstream")
	require.Len(t, next, 1)
	// only a failed connection moves on: never a POST (non_idempotent), never a GET after the full read timeout
	require.Equal(t, []string{"error"}, next[0])

	require.Equal(t, [][]string{{"on"}}, args1(g.http, "gzip"))
	types := args1(g.http, "gzip_types")
	require.Len(t, types, 1)
	for _, ty := range []string{"application/json", "application/javascript", "text/css"} {
		require.Contains(t, types[0], ty)
	}
	for p := range tokenPaths {
		require.Equal(t, [][]string{{"off"}}, args1(g.resolve(t, p), "gzip"), "%s returns tokens: no compression", p)
	}
	// refreshToken: the guest zone (keyed by address when no Authorization header is sent), never the login zone
	require.Equal(t, []string{"yt_guest", "yt_ip"}, zones(g.resolve(t, "/api/v1/auth/refresh")))
}

// TestNfrGw_MaintenancePage: when `web` is down, the site routes answer 503 with a static HTML page, not JSON.
func TestNfrGw_MaintenancePage(t *testing.T) {
	g := loadGateway(t)
	m := g.named(t, "yt_maintenance")
	require.Equal(t, [][]string{{"text/html; charset=utf-8"}}, args1(m, "default_type"))
	ret := args1(m, "return")
	require.Len(t, ret, 1)
	require.Equal(t, "503", ret[0][0])
	require.Contains(t, ret[0][1], yterr.ErrUnavailable.Message)
	for _, uri := range []string{"/", "/admin/tickets"} {
		require.Contains(t, args1(g.resolve(t, uri), "error_page"), []string{"502", "503", "504", "=", "@yt_maintenance"}, uri)
	}
}

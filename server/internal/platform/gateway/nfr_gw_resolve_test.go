package gateway

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestNfrGw_UpstreamsResolveAtRunTime (integration finding 6): after `make up` recreated server, Nginx kept the old
// address of `server:8080` (resolved once at start) and /healthz answered 503 until `nginx -s reload`. Every upstream
// must re-resolve its name at run time through Docker's embedded DNS, often enough that a recreate heals within
// seconds, while keeping the upstream blocks (and their keepalive pools). The image must be new enough for `resolve`
// in open-source Nginx (1.27.3), pinned so a cached older 1.27 image cannot refuse the config. `make smoke` proves the
// running behaviour by recreating server and web alone.
func TestNfrGw_UpstreamsResolveAtRunTime(t *testing.T) {
	g := loadGateway(t)

	res := g.http.all("resolver")
	require.Len(t, res, 1, "one resolver in the http block")
	require.Equal(t, "127.0.0.11", res[0].args[0], "Docker's embedded DNS")
	var valid time.Duration
	for _, a := range res[0].args[1:] {
		if v, ok := strings.CutPrefix(a, "valid="); ok {
			if v != "" && v[len(v)-1] >= '0' && v[len(v)-1] <= '9' {
				v += "s" // Nginx reads a bare number as seconds
			}
			d, err := time.ParseDuration(v)
			require.NoError(t, err, a)
			valid = d
		}
	}
	require.Positive(t, valid, "resolver valid= overrides Docker's 600 s TTL")
	require.LessOrEqual(t, valid, 10*time.Second, "a recreated container is found again within seconds")
	require.Contains(t, res[0].args, "ipv6=off", "compose networks are IPv4 only")
	require.Len(t, g.http.all("resolver_timeout"), 1)

	ups := g.http.all("upstream")
	require.Len(t, ups, 3)
	for _, u := range ups {
		name := u.args[0]
		z := u.all("zone")
		require.Len(t, z, 1, "%s: resolve needs a shared-memory zone", name)
		require.Equal(t, name, z[0].args[0], "%s: zone named after the upstream", name)
		servers := u.all("server")
		require.NotEmpty(t, servers, name)
		for _, s := range servers {
			require.Contains(t, s.args[1:], "resolve", "%s: %s is resolved once at start", name, s.args[0])
		}
	}
	keep := map[string]bool{}
	for _, u := range ups {
		keep[u.args[0]] = len(u.all("keepalive")) == 1
	}
	require.Equal(t, map[string]bool{"yt_api": true, "yt_web": false, "yt_minio": true}, keep, "keepalive pools kept")

	compose := readRepoFile(t, "docker-compose.yml")
	m := regexp.MustCompile(`(?m)^    image: nginx:(\d+)\.(\d+)\.(\d+)-alpine\s*$`).FindStringSubmatch(compose)
	require.NotNil(t, m, "the nginx image is pinned to a full version (major.minor.patch)")
	v := [3]int{}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	require.True(t, v[0] > 1 || (v[0] == 1 && (v[1] > 27 || (v[1] == 27 && v[2] >= 3))),
		"nginx %s.%s.%s: `server ... resolve` needs open-source Nginx >= 1.27.3", m[1], m[2], m[3])

	smoke := readRepoFile(t, "infra", "smoke.sh")
	require.Contains(t, smoke, `up -d --force-recreate --no-deps "$svc"`, "smoke recreates an upstream alone")
	require.Contains(t, smoke, "recreate_reaches server /healthz", "smoke checks /healthz after recreating server")
}

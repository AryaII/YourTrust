package skeleton

// NFR-SKEL (PRD 9 部署（Docker）: docker compose 一键拉起全部服务；健康检查；CI 全绿；迁移可回滚). These tests read the
// skeleton's files without Docker. What only a running stack can prove (images build, containers become healthy,
// 44 tables, Kafka round trip, MinIO bucket, ES green) is `make up` + `make smoke`, run by the CI job compose-smoke.

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// noHealthcheck: long-running services that cannot have a health check, and why. Each needs a one-shot readiness
// job that depends on it, and infra/smoke.sh must list exactly these names in NO_HEALTHCHECK.
var noHealthcheck = map[string]string{
	"minio": "CI-037: the Chainguard image has no shell, curl or wget; readiness is the minio-ready job",
}

// TestNfrSkel_EveryServiceIsHealthCheckedOrAJob: `make up` runs `docker compose up --wait`, which only returns once
// every long-running container is healthy and every one-shot job has exited 0. So every long-running service needs a
// health check (compose or Dockerfile HEALTHCHECK), and every one-shot job needs a dependent that waits for it with
// service_completed_successfully (otherwise --wait does not wait for the job, see the Makefile).
func TestNfrSkel_EveryServiceIsHealthCheckedOrAJob(t *testing.T) {
	s := loadStack(t)
	waitedFor := map[string]bool{}
	for _, name := range s.names() {
		for dep, d := range s.services[name].DependsOn {
			if d.Condition == "service_completed_successfully" {
				waitedFor[dep] = true
			}
		}
	}
	for _, name := range s.names() {
		svc := s.services[name]
		switch {
		case s.isJob(name):
			require.True(t, s.defaultProfile(name), "job %s must start with `make up`", name)
			require.Nil(t, svc.Healthcheck, "job %s exits; a health check makes no sense", name)
			require.True(t, waitedFor[name], "job %s: no service waits for it with service_completed_successfully", name)
		case noHealthcheck[name] != "":
			require.Empty(t, s.health(name), "%s is listed in noHealthcheck but has a health check now: remove it from the list", name)
			var readiness []string
			for _, other := range s.names() {
				if _, ok := s.services[other].DependsOn[name]; ok && s.isJob(other) && waitedFor[other] {
					readiness = append(readiness, other)
				}
			}
			require.NotEmpty(t, readiness, "%s has no health check and no readiness job that others wait for", name)
		default:
			require.NotEmpty(t, s.health(name), "long-running service %s has no health check (compose or Dockerfile)", name)
		}
	}

	// smoke.sh tolerates "running without health" for exactly the same services
	m := regexp.MustCompile(`(?m)^NO_HEALTHCHECK="([^"]*)"`).FindStringSubmatch(readRepoFile(t, "infra", "smoke.sh"))
	require.NotNil(t, m, "infra/smoke.sh: NO_HEALTHCHECK not found")
	smokeList := strings.Fields(m[1])
	var want []string
	for n := range noHealthcheck {
		want = append(want, n)
	}
	sort.Strings(smokeList)
	sort.Strings(want)
	require.Equal(t, want, smokeList, "infra/smoke.sh NO_HEALTHCHECK must equal the services without a health check")
}

// TestNfrSkel_DependsOnConditionsCanBeMet: every depends_on target exists and is started by the same `make up`, the
// condition is one the target can reach (service_healthy needs a health check, service_completed_successfully needs
// a one-shot job), service_started is used only where nothing stronger exists, and the graph has no cycle.
func TestNfrSkel_DependsOnConditionsCanBeMet(t *testing.T) {
	s := loadStack(t)
	for _, name := range s.names() {
		for dep, d := range s.services[name].DependsOn {
			_, ok := s.services[dep]
			require.True(t, ok, "%s depends on unknown service %s", name, dep)
			if s.defaultProfile(name) {
				require.True(t, s.defaultProfile(dep), "%s starts with `make up` but depends on %s, which is in a profile", name, dep)
			}
			switch d.Condition {
			case "service_healthy":
				require.NotEmpty(t, s.health(dep), "%s waits for %s to be healthy, but %s has no health check", name, dep, dep)
			case "service_completed_successfully":
				require.True(t, s.isJob(dep), "%s waits for %s to complete, but %s is not a one-shot job", name, dep, dep)
			case "service_started":
				require.Empty(t, s.health(dep), "%s -> %s: use service_healthy, %s has a health check", name, dep, dep)
				require.False(t, s.isJob(dep), "%s -> %s: use service_completed_successfully for a job", name, dep)
			default:
				t.Fatalf("%s -> %s: unknown condition %q", name, dep, d.Condition)
			}
		}
		require.False(t, s.closure(name)[name], "depends_on cycle through %s", name)
	}
}

// TestNfrSkel_AppServicesWaitForTheirMiddleware: one `make up` brings the stack up in the right order. The Go server
// and worker start after the schema is migrated, Redis is healthy, the Kafka topics exist and the MinIO bucket
// exists; the gateway starts after the server and the static site are healthy. Elasticsearch is deliberately not
// waited for: search falls back to PostgreSQL (E36).
func TestNfrSkel_AppServicesWaitForTheirMiddleware(t *testing.T) {
	s := loadStack(t)
	want := map[string][]string{
		"migrate":    {"postgres"},
		"server":     {"postgres", "migrate", "redis", "kafka", "kafka-init", "minio", "minio-ready", "minio-init"},
		"worker":     {"postgres", "migrate", "redis", "kafka", "kafka-init", "minio", "minio-ready", "minio-init"},
		"ai-service": {"kafka", "kafka-init"},
		"kafka-init": {"kafka"},
		"minio-init": {"minio", "minio-ready"},
		"nginx":      {"server", "web", "minio"}, // so the edge serves from its first request; names resolve at run time (finding 6)
	}
	for svc, deps := range want {
		require.Contains(t, s.services, svc)
		got := s.closure(svc)
		for _, d := range deps {
			require.True(t, got[d], "%s does not wait (directly or indirectly) for %s", svc, d)
		}
	}
	require.False(t, s.closure("server")["elasticsearch"], "server must not wait for elasticsearch (E36 fallback)")

	// the migrate job and the app containers run the same image, which carries db/migrations
	require.Equal(t, []string{"/app/api", "migrate", "up"}, s.services["migrate"].Command)
	require.Equal(t, "/app/db/migrations", s.services["migrate"].Environment["YT_MIGRATIONS_DIR"])
	require.Contains(t, readRepoFile(t, "server", "Dockerfile"), "COPY db/migrations /app/db/migrations")
}

// TestNfrSkel_HealthChecksHitServedEndpoints: every health check asks the port and route the service really serves.
func TestNfrSkel_HealthChecksHitServedEndpoints(t *testing.T) {
	s := loadStack(t)
	localURL := regexp.MustCompile(`http://127\.0\.0\.1(?::(\d+))?(/[A-Za-z0-9_./-]*)`)
	probe := func(svc string) (port, path string) {
		t.Helper()
		m := localURL.FindStringSubmatch(s.health(svc))
		require.NotNil(t, m, "%s: health check %q does not probe a local URL", svc, s.health(svc))
		port = m[1]
		if port == "" {
			port = "80"
		}
		return port, m[2]
	}
	addrPort := func(svc string) string {
		t.Helper()
		_, p, err := net.SplitHostPort(s.services[svc].Environment["YT_HTTP_ADDR"])
		require.NoError(t, err, "%s: YT_HTTP_ADDR", svc)
		return p
	}

	// Go server and worker: the distroless image has no curl, so `api healthcheck <url>` probes the HTTP server.
	require.Regexp(t, `args\[0\] == "healthcheck"`, readRepoFile(t, "server", "cmd", "api", "main.go"))
	httpx := readRepoFile(t, "server", "internal", "platform", "httpx", "httpx.go")
	for svc, path := range map[string]string{"server": "/readyz", "worker": "/healthz"} {
		require.True(t, strings.HasPrefix(s.health(svc), "/app/api healthcheck "), "%s: %q", svc, s.health(svc))
		port, got := probe(svc)
		require.Equal(t, addrPort(svc), port, "%s: health check port vs YT_HTTP_ADDR", svc)
		require.Equal(t, path, got, svc)
		require.Contains(t, httpx, `e.GET("`+path+`"`, "httpx.Health does not serve %s", path)
	}
	require.Contains(t, readRepoFile(t, "server", "cmd", "worker", "main.go"), "httpx.Health(e,")

	// ai-service: Dockerfile HEALTHCHECK on the uvicorn port, route defined in main.py
	port, path := probe("ai-service")
	require.Contains(t, s.dockerCmd["ai-service"], `"--port", "`+port+`"`)
	require.Equal(t, "/healthz", path)
	require.Contains(t, readRepoFile(t, "ai-service", "yt_ai", "main.py"), `@app.get("/healthz")`)

	// web: Dockerfile HEALTHCHECK on the static server's port
	port, path = probe("web")
	require.Equal(t, "/index.html", path)
	require.Regexp(t, `(?m)^\s*listen `+port+`;`, readRepoFile(t, "web", "nginx-static.conf"))

	// gateway: the internal health listener of infra/nginx/nginx.conf
	port, path = probe("nginx")
	conf := readRepoFile(t, "infra", "nginx", "nginx.conf")
	require.Regexp(t, `(?m)^\s*listen `+port+`;`, conf)
	require.Contains(t, conf, "location = "+path+" ")

	// prism (profile mock): the port it is told to listen on
	port, _ = probe("prism")
	cmd := strings.Join(s.services["prism"].Command, " ")
	require.Contains(t, cmd, "-p "+port)

	// middleware: the checks use the in-container ports / credentials compose configures
	require.Contains(t, s.health("postgres"), "pg_isready")
	require.Contains(t, s.health("redis"), `REDISCLI_AUTH="$$REDIS_PASSWORD"`) // $$: compose escape, the container expands it
	require.Contains(t, s.services["kafka"].Environment["KAFKA_LISTENERS"], "INTERNAL://0.0.0.0:29092")
	require.Contains(t, s.health("kafka"), "--bootstrap-server localhost:29092")
	require.Contains(t, s.health("elasticsearch"), "http://localhost:9200/_cluster/health")
}

// TestNfrSkel_EnvExampleCoversCompose: `cp .env.example .env && make up` is enough. Every variable compose reads is
// in .env.example, and the variables .env.example offers for compose and for the AI service reach them.
func TestNfrSkel_EnvExampleCoversCompose(t *testing.T) {
	ex := envExample(t)
	all := map[string]bool{}
	for _, vars := range ex {
		for _, v := range vars {
			all[v] = true
		}
	}
	base := readRepoFile(t, "docker-compose.yml")
	over := readRepoFile(t, "docker-compose.override.yml")
	used := composeVars(base + "\n" + over)
	for v := range used {
		require.True(t, all[v], "docker compose reads ${%s}, but .env.example does not set it", v)
	}

	composeSection := "docker compose (owner's host / CI)"
	require.NotEmpty(t, ex[composeSection], ".env.example: section %q not found", composeSection)
	smoke := readRepoFile(t, "infra", "smoke.sh")
	for _, v := range ex[composeSection] {
		require.True(t, used[v] || strings.Contains(smoke, v), ".env.example %s is read by neither compose nor smoke.sh", v)
	}
	require.NotEmpty(t, ex["shared secrets"])
	for _, v := range ex["shared secrets"] {
		require.True(t, used[v], "shared secret %s does not reach compose", v)
	}

	s := loadStack(t)
	require.NotEmpty(t, ex["ai-service"])
	for _, v := range ex["ai-service"] {
		_, ok := s.services["ai-service"].Environment[v]
		require.True(t, ok, ".env.example %s does not reach the ai-service container (docker-compose.yml)", v)
	}
	// the Go processes fail fast without YT_PG_DSN (config.Load); compose gives it to every Go container
	for _, svc := range []string{"migrate", "server", "worker"} {
		require.NotEmpty(t, s.services[svc].Environment["YT_PG_DSN"], svc)
		require.NotEmpty(t, s.services[svc].Environment["YT_JWT_SECRET"], svc)
	}
}

// TestNfrSkel_BuildContextsAndCopySources: every image compose builds has its Dockerfile, and every file a COPY
// takes from the build context exists and is not dropped by .dockerignore.
func TestNfrSkel_BuildContextsAndCopySources(t *testing.T) {
	s := loadStack(t)
	ignored := map[string]bool{}
	for _, l := range strings.Split(readRepoFile(t, ".dockerignore"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "!") && !strings.ContainsAny(l, "*") {
			ignored[l] = true
		}
	}
	require.True(t, ignored[".env"], ".dockerignore must keep .env out of the build context")
	require.True(t, ignored["agent.env"], ".dockerignore must keep agent.env out of the build context")

	built := 0
	for _, name := range s.names() {
		svc := s.services[name]
		if svc.Build == nil {
			require.NotEmpty(t, svc.Image, "%s has neither build nor image", name)
			continue
		}
		built++
		ctx := filepath.Join(s.root, svc.Build.Context)
		b, err := os.ReadFile(s.dockerfile(svc))
		require.NoError(t, err)
		copies := 0
		for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
			f := strings.Fields(line)
			if len(f) < 3 || (f[0] != "COPY" && f[0] != "ADD") {
				continue
			}
			args, fromStage := []string{}, false
			for _, a := range f[1:] {
				switch {
				case strings.HasPrefix(a, "--from"):
					fromStage = true
				case !strings.HasPrefix(a, "--"):
					args = append(args, a)
				}
			}
			if fromStage {
				continue // copies from an earlier build stage, not from the context
			}
			if strings.HasPrefix(args[0], "[") { // JSON form: COPY ["src", ..., "dest"]
				var arr []string
				require.NoError(t, json.Unmarshal([]byte(strings.Join(args, " ")), &arr), "%s: %s", name, line)
				args = arr
			}
			require.GreaterOrEqual(t, len(args), 2, "%s: %s", name, line)
			copies++
			for _, src := range args[:len(args)-1] {
				matches, err := filepath.Glob(filepath.Join(ctx, src))
				require.NoError(t, err)
				require.NotEmpty(t, matches, "%s: COPY source %s missing from the build context", name, src)
				top := strings.SplitN(filepath.ToSlash(filepath.Clean(src)), "/", 2)[0]
				require.False(t, ignored[top], "%s: COPY %s is excluded by .dockerignore", name, src)
			}
		}
		if name == "server" || name == "ai-service" || name == "web" { // images of repository code (ES only adds a plugin)
			require.Positive(t, copies, "%s: no COPY from the build context found", name)
		}
	}
	require.GreaterOrEqual(t, built, 3, "server, ai-service and web are built from this repository")
}

// TestNfrSkel_HostPortsMatchFirewall: the ports compose publishes on YT_BIND for the agents are exactly the host ports
// the sandbox firewall lets through (docker-compose.yml header; .devcontainer/init-firewall.sh HOST_PORTS).
func TestNfrSkel_HostPortsMatchFirewall(t *testing.T) {
	s := loadStack(t)
	// the override file holds host ports only: anything else there (healthcheck, profiles, depends_on) would be merged
	// by Docker but is not modelled by these tests
	var over struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(readRepoFile(t, "docker-compose.override.yml")), &over))
	for name, keys := range over.Services {
		for k := range keys {
			require.Equal(t, "ports", k, "docker-compose.override.yml: %s sets %q; keep everything but ports in docker-compose.yml", name, k)
		}
	}
	for _, name := range s.names() {
		require.Empty(t, s.services[name].Ports, "docker-compose.yml: %s publishes ports; host ports live in the override file", name)
	}

	published := map[int]bool{}
	for name, svc := range s.override {
		_, ok := s.services[name]
		require.True(t, ok, "override publishes ports of unknown service %s", name)
		for _, p := range svc.Ports {
			if !strings.HasPrefix(p, "${YT_BIND") {
				continue // 127.0.0.1-only ports (MinIO console, http->https redirect) are for the owner's browser
			}
			parts := strings.Split(p, ":")
			n, err := strconv.Atoi(parts[len(parts)-2])
			require.NoError(t, err, p)
			published[n] = true
		}
	}
	delete(published, 443) // https://localhost for the owner; the sandbox uses 8443 (same container port)

	m := regexp.MustCompile(`(?m)^HOST_PORTS=\(([0-9 ]+)\)`).FindStringSubmatch(readRepoFile(t, ".devcontainer", "init-firewall.sh"))
	require.NotNil(t, m, ".devcontainer/init-firewall.sh: HOST_PORTS not found")
	firewall := map[int]bool{}
	for _, f := range strings.Fields(m[1]) {
		n, err := strconv.Atoi(f)
		require.NoError(t, err)
		firewall[n] = true
	}
	require.Equal(t, firewall, published)
}

// TestNfrSkel_MakeTargetsOfAgentsMd: every `make <target>` of AGENTS.md §5 exists in the Makefile, and `make up`
// waits for health (`--wait`) instead of returning while containers are still starting.
func TestNfrSkel_MakeTargetsOfAgentsMd(t *testing.T) {
	agents := readRepoFile(t, "AGENTS.md")
	start := strings.Index(agents, "## 5. Commands")
	require.GreaterOrEqual(t, start, 0)
	section := agents[start:]
	section = section[:strings.Index(section[3:], "\n## ")+3]
	targets := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^make ([a-z][a-z-]*)`).FindAllStringSubmatch(section, -1) {
		targets[m[1]] = true
	}
	require.GreaterOrEqual(t, len(targets), 20, "AGENTS.md §5 lists the make targets")

	mk := readRepoFile(t, "Makefile")
	phonySet := map[string]bool{}
	for _, phony := range regexp.MustCompile(`(?m)^\.PHONY:((?:[^\n]*\\\n)*[^\n]*)`).FindAllStringSubmatch(mk, -1) {
		for _, f := range strings.Fields(strings.ReplaceAll(phony[1], "\\", " ")) {
			phonySet[f] = true
		}
	}
	require.True(t, phonySet["deps"], "the .PHONY parser must read the last name of a continued line")
	for tg := range targets {
		require.Regexp(t, `(?m)^`+regexp.QuoteMeta(tg)+`:`, mk, "Makefile has no target %s (AGENTS.md §5)", tg)
		require.True(t, phonySet[tg], "Makefile: %s is not .PHONY", tg)
	}
	up := regexp.MustCompile(`(?m)^up:.*\n((?:\t.*\n)+)`).FindStringSubmatch(mk)
	require.NotNil(t, up)
	require.Contains(t, up[1], "up -d --build --wait")
	smoke := regexp.MustCompile(`(?m)^smoke:.*\n((?:\t.*\n)+)`).FindStringSubmatch(mk)
	require.NotNil(t, smoke)
	require.Contains(t, smoke[1], "infra/smoke.sh")
}

// migration is one up/down pair of db/migrations.
type migration struct {
	version  int
	name     string
	up, down string
}

func loadMigrations(t *testing.T) []migration {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "db", "migrations")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	re := regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.(up|down)\.sql$`)
	byVersion := map[int]*migration{}
	for _, e := range entries {
		m := re.FindStringSubmatch(e.Name())
		require.NotNil(t, m, "db/migrations/%s: not NNNN_name.up.sql / .down.sql (golang-migrate)", e.Name())
		v, _ := strconv.Atoi(m[1])
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		mig := byVersion[v]
		if mig == nil {
			mig = &migration{version: v, name: m[2]}
			byVersion[v] = mig
		}
		require.Equal(t, mig.name, m[2], "version %04d has two names", v)
		if m[3] == "up" {
			mig.up = string(b)
		} else {
			mig.down = string(b)
		}
	}
	out := make([]migration, 0, len(byVersion))
	for _, m := range byVersion {
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out
}

// sqlCode drops comments so that names in comments do not count.
func sqlCode(src string) string {
	src = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(src, "")
	return regexp.MustCompile(`--[^\n]*`).ReplaceAllString(src, "")
}

// TestNfrSkel_MigrationsArePairedAndReversible: migrations are numbered 0001.. without gaps, each has an up and a
// non-empty down, and each down removes what its up creates: tables (partitions go with their parent), functions,
// domains, types, sequences and columns; an index or constraint added to a table of an earlier migration is dropped
// by name. The integration test TestNfrSkel_MigrationsRoundTrip_Integration runs them for real.
func TestNfrSkel_MigrationsArePairedAndReversible(t *testing.T) {
	migs := loadMigrations(t)
	require.NotEmpty(t, migs)
	ident := `(?:IF NOT EXISTS\s+)?"?([a-z_][a-z0-9_]*)"?`
	creates := map[string]*regexp.Regexp{
		"TABLE":    regexp.MustCompile(`(?i)\bCREATE\s+(?:UNLOGGED\s+)?TABLE\s+` + ident + `(\s+PARTITION\s+OF)?`),
		"FUNCTION": regexp.MustCompile(`(?i)\bCREATE\s+(?:OR\s+REPLACE\s+)?FUNCTION\s+` + ident),
		"DOMAIN":   regexp.MustCompile(`(?i)\bCREATE\s+DOMAIN\s+` + ident),
		"TYPE":     regexp.MustCompile(`(?i)\bCREATE\s+TYPE\s+` + ident),
		"SEQUENCE": regexp.MustCompile(`(?i)\bCREATE\s+SEQUENCE\s+` + ident),
	}
	createIndex := regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?` + ident + `\s+ON\s+(?:ONLY\s+)?"?([a-z_][a-z0-9_]*)`)
	unnamedIndex := regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?ON\b`)
	alterTable := `(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?"?([a-z_][a-z0-9_]*)"?\s+`
	addColumn := regexp.MustCompile(alterTable + `ADD\s+(?:COLUMN\s+)?` + ident)
	addConstraint := regexp.MustCompile(alterTable + `ADD\s+CONSTRAINT\s+"?([a-z_][a-z0-9_]*)`)
	notAColumn := map[string]bool{"constraint": true, "primary": true, "unique": true, "check": true, "foreign": true, "exclude": true}

	tables := 0
	for i, m := range migs {
		require.Equal(t, i+1, m.version, "migration numbers must run 0001, 0002, ... without gaps")
		require.NotEmpty(t, strings.TrimSpace(sqlCode(m.up)), "%04d_%s: up is missing or empty", m.version, m.name)
		require.NotEmpty(t, strings.TrimSpace(sqlCode(m.down)), "%04d_%s: down is missing or empty", m.version, m.name)
		up, down := sqlCode(m.up), strings.ToLower(sqlCode(m.down))
		drops := func(kind, name string) bool {
			return regexp.MustCompile(`\bdrop\s+` + strings.ToLower(kind) + `\s+(?:if\s+exists\s+)?"?` + name + `\b`).MatchString(down)
		}
		createdHere := map[string]bool{}
		for kind, re := range creates {
			for _, c := range re.FindAllStringSubmatch(up, -1) {
				name := strings.ToLower(c[1])
				if kind == "TABLE" {
					createdHere[name] = true
					if c[2] != "" {
						continue // a partition is dropped with its parent
					}
					tables++
				}
				require.True(t, drops(kind, name), "%04d_%s: up creates %s %s, down does not drop it", m.version, m.name, kind, name)
			}
		}
		for _, c := range createIndex.FindAllStringSubmatch(up, -1) {
			if !createdHere[strings.ToLower(c[2])] {
				require.True(t, drops("INDEX", strings.ToLower(c[1])), "%04d_%s: index %s on an older table is not dropped", m.version, m.name, c[1])
			}
		}
		require.False(t, unnamedIndex.MatchString(up), "%04d_%s: name every index, so that its down can drop it", m.version, m.name)
		for _, c := range addColumn.FindAllStringSubmatch(up, -1) {
			if notAColumn[strings.ToLower(c[2])] {
				continue // ADD CONSTRAINT is checked below; ADD PRIMARY KEY etc. go with the table or the constraint
			}
			if !createdHere[strings.ToLower(c[1])] {
				require.Regexp(t, `\bdrop\s+column\s+(?:if\s+exists\s+)?"?`+strings.ToLower(c[2])+`\b`, down,
					"%04d_%s: column %s.%s is not dropped", m.version, m.name, c[1], c[2])
			}
		}
		for _, c := range addConstraint.FindAllStringSubmatch(up, -1) {
			if !createdHere[strings.ToLower(c[1])] {
				require.Regexp(t, `\bdrop\s+constraint\s+(?:if\s+exists\s+)?"?`+strings.ToLower(c[2])+`\b`, down,
					"%04d_%s: constraint %s is not dropped", m.version, m.name, c[2])
			}
		}
	}

	// the table count the smoke test and tools/db_test.sh expect is the count the migrations create
	overview := regexp.MustCompile(`Tables: (\d+)`).FindStringSubmatch(readRepoFile(t, "db", "schema-overview.md"))
	require.NotNil(t, overview)
	require.Equal(t, overview[1], strconv.Itoa(tables), "db/schema-overview.md table count vs CREATE TABLE in db/migrations")
	require.Contains(t, readRepoFile(t, "infra", "smoke.sh"), `[ "$tables" = `+overview[1]+` ]`)
	require.Contains(t, readRepoFile(t, "tools", "db_test.sh"), `[ "$tables" = "`+overview[1]+`" ]`)
}

// TestNfrSkel_CIRunsTheSkeleton: CI proves what these file checks cannot: the db job rolls every migration back and
// re-applies it, the compose-smoke job runs `make up` and `make smoke`, the server job runs the unit tests and the
// server-integration job runs the integration tests (its own job since 2026-12-27, so that the two run side by side).
func TestNfrSkel_CIRunsTheSkeleton(t *testing.T) {
	ci := readRepoFile(t, ".github", "workflows", "ci.yml")
	job := func(name string) string {
		t.Helper()
		start := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `:\s*$`).FindStringIndex(ci)
		require.NotNil(t, start, "ci.yml: job %s missing", name)
		rest := ci[start[1]:]
		if end := regexp.MustCompile(`(?m)^  [a-z][a-z0-9-]*:\s*$`).FindStringIndex(rest); end != nil {
			rest = rest[:end[0]]
		}
		return rest
	}
	db := job("db")
	require.Contains(t, db, "make db-test")
	require.Contains(t, db, "for f in db/migrations/*.up.sql; do make migrate-down; done")
	require.Regexp(t, `make migrate\n`, db)

	smoke := job("compose-smoke")
	require.Contains(t, smoke, "make up")
	require.Contains(t, smoke, "run: make smoke")
	require.Contains(t, smoke, "docker-compose|infra/|Makefile", "compose-smoke must run when the skeleton changes")

	require.Contains(t, job("server"), "go test -race ./...")
	require.Contains(t, job("server-integration"), "go test -tags integration")
}

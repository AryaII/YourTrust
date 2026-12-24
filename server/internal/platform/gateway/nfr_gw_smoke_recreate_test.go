package gateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// smokeStubs are fake docker, curl and sleep for running smoke.sh's recreate_reaches without Docker. Behaviour comes
// from the environment: ADDR=change|same|none (what `getent hosts` prints inside nginx, before and after the
// recreate), UP=ok|fail, HEALTH (the container's health status), CODE (curl's status code).
const stubDocker = `#!/usr/bin/env bash
case "$*" in
  *"exec -T nginx getent hosts"*)
    n=$(cat "$STUB_DIR/getent" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$STUB_DIR/getent"
    case "$ADDR" in
      change) echo "172.18.0.$n  $5" ;;
      same)   echo "172.18.0.9  $5" ;;
      none)   exit 2 ;;
    esac ;;
  *"up -d --force-recreate --no-deps"*) [ "$UP" = ok ] ;;
  *"ps -q"*) echo cid123 ;;
  "inspect -f "*) echo "$HEALTH" ;;
  *) echo "unexpected docker $*" >&2; exit 3 ;;
esac
`

const stubCurl = `#!/usr/bin/env bash
printf '%s' "$CODE"
`

// TestNfrGw_SmokeRecreateStepNeverAborts (review of integration finding 6): smoke.sh runs under `set -euo pipefail`,
// so recreate_reaches must record every outcome with pass/fail/WARN and return 0. A function whose last command is a
// false `[ ... ] && echo` returns 1, and the script stopped right after the first PASS with no FAIL line. This runs
// the real function from infra/smoke.sh, for server and then web, with stub docker/curl on PATH.
func TestNfrGw_SmokeRecreateStepNeverAborts(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	src := readRepoFile(t, "infra", "smoke.sh")
	fn := regexp.MustCompile(`(?ms)^recreate_reaches\(\) \{.*?^\}\n`).FindString(src)
	require.NotEmpty(t, fn, "recreate_reaches in infra/smoke.sh")

	bin := t.TempDir()
	for name, body := range map[string]string{"docker": stubDocker, "curl": stubCurl, "sleep": "#!/usr/bin/env bash\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755))
	}
	script := "set -euo pipefail\nC=(docker compose)\nGW=https://localhost\nfails=0\n" +
		"pass() { echo \"PASS $*\"; }\nfail() { echo \"FAIL $*\"; fails=$((fails + 1)); }\n" + fn +
		"recreate_reaches server /healthz\nrecreate_reaches web /\necho \"DONE fails=$fails\"\n"

	cases := []struct {
		name, addr, up, health, code string
		want                         []string
		fails                        string
	}{
		{"address changes, 200", "change", "ok", "healthy", "200",
			[]string{"PASS nginx: server recreated (address 172.18.0.1 -> 172.18.0.2), /healthz", "PASS nginx: web recreated"}, "0"},
		{"same address, 200", "same", "ok", "healthy", "200", []string{"PASS nginx: server", "WARN server kept its address"}, "0"},
		{"address unreadable, 200", "none", "ok", "healthy", "200", []string{"PASS nginx: server", "WARN server: address not read"}, "0"},
		{"stale upstream, 503", "change", "ok", "healthy", "503", []string{"FAIL nginx: server recreated", "-> 503 after 20 s"}, "2"},
		{"never healthy", "change", "ok", "starting", "200", []string{"FAIL recreate server: container not healthy"}, "2"},
		{"recreate fails", "change", "fail", "healthy", "200", []string{"FAIL recreate server: docker compose up failed"}, "2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_DIR="+state,
				"ADDR="+tc.addr, "UP="+tc.up, "HEALTH="+tc.health, "CODE="+tc.code)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "the step aborted the script:\n%s", out)
			for _, w := range tc.want {
				require.Contains(t, string(out), w)
			}
			require.True(t, strings.HasSuffix(strings.TrimSpace(string(out)), "DONE fails="+tc.fails), "%s", out)
		})
	}
}

package skeleton

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// repoRoot walks up from the package directory to the folder that holds docker-compose.yml.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "docker-compose.yml")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "docker-compose.yml not found above the test directory")
		dir = parent
	}
}

func readRepoFile(t *testing.T, rel ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{repoRoot(t)}, rel...)...))
	require.NoError(t, err)
	return string(b)
}

// ── docker-compose.yml ────────────────────────────────────────────────────────────────────────────────────────────

type healthcheck struct {
	Test    any  `yaml:"test"`
	Disable bool `yaml:"disable"`
}

// cmd is the health check command as one string ("CMD-SHELL x" -> "x"; ["CMD", a, b] -> "a b"); ["NONE"] -> ""
// (the check is disabled).
func (h *healthcheck) cmd() string {
	switch v := h.Test.(type) {
	case string:
		if strings.TrimSpace(v) == "NONE" {
			return ""
		}
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for i, p := range v {
			s := fmt.Sprint(p)
			if i == 0 && s == "NONE" {
				return ""
			}
			if i == 0 && (s == "CMD" || s == "CMD-SHELL") {
				continue
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, " ")
	}
	return ""
}

type dependency struct {
	Condition string `yaml:"condition"`
}

// dependsOn accepts both compose forms: a list of names (condition service_started) or a map name -> {condition}.
type dependsOn map[string]dependency

func (d *dependsOn) UnmarshalYAML(n *yaml.Node) error {
	*d = dependsOn{}
	if n.Kind == yaml.SequenceNode {
		var names []string
		if err := n.Decode(&names); err != nil {
			return err
		}
		for _, s := range names {
			(*d)[s] = dependency{Condition: "service_started"}
		}
		return nil
	}
	var m map[string]dependency
	if err := n.Decode(&m); err != nil {
		return err
	}
	for k, v := range m {
		if v.Condition == "" {
			v.Condition = "service_started"
		}
		(*d)[k] = v
	}
	return nil
}

// buildSpec accepts `build: ./dir` and `build: {context, dockerfile}`.
type buildSpec struct {
	Context    string `yaml:"context"`
	Dockerfile string `yaml:"dockerfile"`
}

func (b *buildSpec) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		b.Context = n.Value
		return nil
	}
	type plain buildSpec
	return n.Decode((*plain)(b))
}

type service struct {
	Image       string            `yaml:"image"`
	Build       *buildSpec        `yaml:"build"`
	Command     []string          `yaml:"command"`
	Environment map[string]string `yaml:"environment"`
	DependsOn   dependsOn         `yaml:"depends_on"`
	Healthcheck *healthcheck      `yaml:"healthcheck"`
	Restart     string            `yaml:"restart"`
	Profiles    []string          `yaml:"profiles"`
	Ports       []string          `yaml:"ports"`
}

type stack struct {
	t        *testing.T
	root     string
	services map[string]*service
	override map[string]*service
	// dockerHealth is the HEALTHCHECK of the final stage of the service's Dockerfile ("" if none or no build).
	dockerHealth map[string]string
	dockerCmd    map[string]string
}

func loadStack(t *testing.T) *stack {
	t.Helper()
	s := &stack{t: t, root: repoRoot(t), dockerHealth: map[string]string{}, dockerCmd: map[string]string{}}
	var base, over struct {
		Services map[string]*service `yaml:"services"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(readRepoFile(t, "docker-compose.yml")), &base))
	require.NoError(t, yaml.Unmarshal([]byte(readRepoFile(t, "docker-compose.override.yml")), &over))
	require.NotEmpty(t, base.Services)
	s.services, s.override = base.Services, over.Services
	for name, svc := range s.services {
		if svc.Build == nil {
			continue
		}
		df := s.dockerfile(svc)
		b, err := os.ReadFile(df)
		require.NoError(t, err, "service %s: Dockerfile", name)
		s.dockerHealth[name], s.dockerCmd[name] = finalStage(string(b))
	}
	return s
}

func (s *stack) dockerfile(svc *service) string {
	name := svc.Build.Dockerfile
	if name == "" {
		name = "Dockerfile"
	}
	return filepath.Join(s.root, svc.Build.Context, name)
}

func (s *stack) names() []string {
	out := make([]string, 0, len(s.services))
	for n := range s.services {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// isJob: a one-shot container (`restart: "no"`) that must exit 0.
func (s *stack) isJob(name string) bool { return s.services[name].Restart == "no" }

// health is the command Docker runs to decide "healthy": compose's `test` wins over the Dockerfile's HEALTHCHECK; a
// compose healthcheck with only timings keeps the Dockerfile's command; `disable: true` or ["NONE"] turns it off.
func (s *stack) health(name string) string {
	svc := s.services[name]
	if svc.Healthcheck != nil {
		if svc.Healthcheck.Disable {
			return ""
		}
		if svc.Healthcheck.Test != nil {
			return svc.Healthcheck.cmd()
		}
	}
	return s.dockerHealth[name]
}

// defaultProfile: started by plain `docker compose up` (and so by `make up`).
func (s *stack) defaultProfile(name string) bool { return len(s.services[name].Profiles) == 0 }

// closure is every service name reaches through depends_on.
func (s *stack) closure(name string) map[string]bool {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(n string) {
		for d := range s.services[n].DependsOn {
			if !seen[d] {
				seen[d] = true
				walk(d)
			}
		}
	}
	walk(name)
	return seen
}

// finalStage returns the HEALTHCHECK command and the CMD of the last stage of a Dockerfile (line continuations joined).
func finalStage(src string) (health, cmd string) {
	src = strings.ReplaceAll(src, "\\\n", " ")
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "FROM "):
			health, cmd = "", ""
		case strings.HasPrefix(upper, "HEALTHCHECK "):
			if i := strings.Index(upper, " CMD "); i >= 0 {
				health = strings.TrimSpace(line[i+len(" CMD "):])
			} else if strings.TrimSpace(upper[len("HEALTHCHECK "):]) == "NONE" {
				health = ""
			}
		case strings.HasPrefix(upper, "CMD "):
			cmd = strings.TrimSpace(line[len("CMD "):])
		}
	}
	return health, cmd
}

// composeVars lists the ${VAR...} and $VAR references of a compose file ($$ escapes are not references).
func composeVars(src string) map[string]bool {
	src = strings.ReplaceAll(src, "$$", "")
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`).FindAllStringSubmatch(src, -1) {
		out[m[1]] = true
	}
	return out
}

// envExample parses .env.example: section title ("docker compose (owner's host / CI)", "ai-service", ...) -> names
// of the variables assigned on uncommented lines.
func envExample(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	section := ""
	for _, line := range strings.Split(readRepoFile(t, ".env.example"), "\n") {
		if m := regexp.MustCompile(`^# ── (.+?) ─`).FindStringSubmatch(line); m != nil {
			section = m[1]
			continue
		}
		if m := regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)=`).FindStringSubmatch(line); m != nil {
			out[section] = append(out[section], m[1])
		}
	}
	return out
}

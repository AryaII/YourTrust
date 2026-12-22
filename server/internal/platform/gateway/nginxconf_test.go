package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A minimal reader for the Nginx configuration language, enough for infra/nginx/nginx.conf: directives with
// arguments end in `;`, blocks are `{ … }`, `#` starts a comment outside quotes, arguments may be '…' or "…" quoted.

type directive struct {
	name  string
	args  []string
	block []*directive // nil for a simple directive
	line  int
}

func (d *directive) String() string {
	return fmt.Sprintf("%s %s (line %d)", d.name, strings.Join(d.args, " "), d.line)
}

// all returns the direct children of d named name.
func (d *directive) all(name string) []*directive {
	var out []*directive
	for _, c := range d.block {
		if c.name == name {
			out = append(out, c)
		}
	}
	return out
}

// one returns the only direct child named name, or nil.
func (d *directive) one(t *testing.T, name string) *directive {
	t.Helper()
	got := d.all(name)
	require.LessOrEqual(t, len(got), 1, "more than one %q in %s", name, d)
	if len(got) == 0 {
		return nil
	}
	return got[0]
}

type token struct {
	text   string
	quoted bool
	line   int
}

func tokenize(src string) ([]token, error) {
	var toks []token
	line := 1
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '{' || c == '}' || c == ';':
			toks = append(toks, token{text: string(c), line: line})
			i++
		case c == '\'' || c == '"':
			start, j := line, i+1
			var b strings.Builder
			for ; j < len(src) && src[j] != c; j++ {
				if src[j] == '\\' && j+1 < len(src) {
					b.WriteByte(src[j])
					j++
				}
				if src[j] == '\n' {
					line++
				}
				b.WriteByte(src[j])
			}
			if j >= len(src) {
				return nil, fmt.Errorf("line %d: unterminated quote", start)
			}
			toks = append(toks, token{text: b.String(), quoted: true, line: start})
			i = j + 1
		default:
			j := i
			for j < len(src) && !strings.ContainsRune(" \t\r\n{};", rune(src[j])) {
				j++
			}
			toks = append(toks, token{text: src[i:j], line: line})
			i = j
		}
	}
	return toks, nil
}

func parseBlock(toks []token, pos int, top bool) ([]*directive, int, error) {
	var out []*directive
	for pos < len(toks) {
		tk := toks[pos]
		if !tk.quoted && tk.text == "}" {
			if top {
				return nil, 0, fmt.Errorf("line %d: unexpected }", tk.line)
			}
			return out, pos + 1, nil
		}
		if !tk.quoted && (tk.text == "{" || tk.text == ";") {
			return nil, 0, fmt.Errorf("line %d: unexpected %s", tk.line, tk.text)
		}
		d := &directive{name: tk.text, line: tk.line}
		pos++
		terminated := false
		for !terminated {
			if pos >= len(toks) {
				return nil, 0, fmt.Errorf("line %d: directive %q not terminated", d.line, d.name)
			}
			a := toks[pos]
			switch {
			case !a.quoted && a.text == ";":
				pos++
				terminated = true
			case !a.quoted && a.text == "{":
				children, next, err := parseBlock(toks, pos+1, false)
				if err != nil {
					return nil, 0, err
				}
				d.block = children
				if d.block == nil {
					d.block = []*directive{}
				}
				pos = next
				terminated = true
			case !a.quoted && a.text == "}":
				return nil, 0, fmt.Errorf("line %d: directive %q not terminated", d.line, d.name)
			default:
				d.args = append(d.args, a.text)
				pos++
			}
		}
		out = append(out, d)
	}
	if !top {
		return nil, 0, fmt.Errorf("missing }")
	}
	return out, pos, nil
}

func parseNginx(src string) (*directive, error) {
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	children, _, err := parseBlock(toks, 0, true)
	if err != nil {
		return nil, err
	}
	return &directive{name: "main", block: children}, nil
}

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

// gw is the parsed edge configuration.
type gw struct {
	http *directive
	tls  *directive // the `listen 443 ssl` server
}

func loadGateway(t *testing.T) gw {
	t.Helper()
	root, err := parseNginx(readRepoFile(t, "infra", "nginx", "nginx.conf"))
	require.NoError(t, err)
	httpBlock := root.one(t, "http")
	require.NotNil(t, httpBlock, "no http block")
	var g = gw{http: httpBlock}
	for _, s := range httpBlock.all("server") {
		for _, l := range s.all("listen") {
			if len(l.args) >= 2 && l.args[0] == "443" && l.args[1] == "ssl" {
				require.Nil(t, g.tls, "two TLS servers")
				g.tls = s
			}
		}
	}
	require.NotNil(t, g.tls, "no `listen 443 ssl` server")
	return g
}

// serverListening returns the server block whose first listen argument is port.
func (g gw) serverListening(t *testing.T, port string) *directive {
	t.Helper()
	for _, s := range g.http.all("server") {
		for _, l := range s.all("listen") {
			if len(l.args) > 0 && l.args[0] == port {
				return s
			}
		}
	}
	t.Fatalf("no server listens on %s", port)
	return nil
}

// named returns the named location @name of the TLS server.
func (g gw) named(t *testing.T, name string) *directive {
	t.Helper()
	for _, l := range g.tls.all("location") {
		if len(l.args) == 1 && l.args[0] == "@"+name {
			return l
		}
	}
	t.Fatalf("no location @%s", name)
	return nil
}

// resolve picks the location of the TLS server that Nginx uses for uri, in Nginx's order: an exact `=` match;
// else the longest prefix, which wins at once if it is `^~`; else the first matching regex in file order;
// else the longest prefix. (The config has no nested locations; the test fails if one appears.)
func (g gw) resolve(t *testing.T, uri string) *directive {
	t.Helper()
	var best *directive
	bestLen := -1
	for _, l := range g.tls.all("location") {
		require.Empty(t, l.all("location"), "nested locations are not modelled: %s", l)
		switch {
		case len(l.args) == 2 && l.args[0] == "=":
			if l.args[1] == uri {
				return l
			}
		case len(l.args) == 2 && l.args[0] == "^~", len(l.args) == 1 && !strings.HasPrefix(l.args[0], "@"):
			p := l.args[len(l.args)-1]
			if strings.HasPrefix(uri, p) && len(p) > bestLen {
				best, bestLen = l, len(p)
			}
		}
	}
	if best != nil && best.args[0] == "^~" {
		return best
	}
	for _, l := range g.tls.all("location") {
		if len(l.args) == 2 && (l.args[0] == "~" || l.args[0] == "~*") {
			expr := l.args[1]
			if l.args[0] == "~*" {
				expr = "(?i)" + expr
			}
			if regexp.MustCompile(expr).MatchString(uri) {
				return l
			}
		}
	}
	require.NotNil(t, best, "no location for %s", uri)
	return best
}

// args1 returns the argument lists of every `name` directive directly in d.
func args1(d *directive, name string) [][]string {
	var out [][]string
	for _, c := range d.all(name) {
		out = append(out, c.args)
	}
	return out
}

// zones returns the sorted zone names of the limit_req directives of a location.
func zones(loc *directive) []string {
	var out []string
	for _, a := range args1(loc, "limit_req") {
		for _, x := range a {
			if strings.HasPrefix(x, "zone=") {
				out = append(out, strings.TrimPrefix(x, "zone="))
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestNfrGw_ParserReadsNestedQuotedComments(t *testing.T) {
	root, err := parseNginx("a 1 '{;}' \"x#y\"; # c {\nb { c d; e { } }\n")
	require.NoError(t, err)
	require.Len(t, root.block, 2)
	require.Equal(t, []string{"1", "{;}", "x#y"}, root.block[0].args)
	require.Equal(t, "b", root.block[1].name)
	require.Equal(t, []string{"d"}, root.block[1].block[0].args)
	require.NotNil(t, root.block[1].block[1].block)
	for _, bad := range []string{"a {", "a }", "a 'x", "a b"} {
		_, err := parseNginx(bad)
		require.Error(t, err, bad)
	}
}

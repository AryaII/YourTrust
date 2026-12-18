package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	write(t, root, "go.mod", "module example.com/srv\n\ngo 1.23\n")
	for rel, body := range files {
		write(t, root, rel, body)
	}
	return root
}

func run(t *testing.T, files map[string]string) []string {
	t.Helper()
	problems, _, err := Check(tree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

const claimAPI = "package claim\n\ntype Reader interface{ Exists(id string) bool }\n\nfunc NewReader() Reader { return nil }\n"

func TestAllowed(t *testing.T) {
	p := run(t, map[string]string{
		"internal/platform/clock/clock.go": "package clock\n",
		"internal/claim/api.go":            claimAPI,
		"internal/claim/store/store.go":    "package store\n",
		"internal/claim/module.go":         "package claim\n\nimport _ \"example.com/srv/internal/claim/store\"\n",
		"internal/bounty/module.go": "package bounty\n\nimport (\n\t\"example.com/srv/internal/claim\"\n\t\"example.com/srv/internal/platform/clock\"\n)\n\n" +
			"var _ clock.Clock\nvar r claim.Reader = claim.NewReader()\n",
	})
	if len(p) != 0 {
		t.Fatalf("expected no problems, got %v", p)
	}
}

func TestNameOutsideAPIIsRejected(t *testing.T) {
	p := run(t, map[string]string{
		"internal/claim/api.go":     claimAPI,
		"internal/claim/module.go":  "package claim\n\nfunc Module() int { return 0 }\n",
		"internal/bounty/module.go": "package bounty\n\nimport \"example.com/srv/internal/claim\"\n\nvar _ = claim.Module()\n",
	})
	if len(p) != 1 || !strings.Contains(p[0], "claim.Module: not declared in internal/claim/api.go") {
		t.Fatalf("got %v", p)
	}
}

func TestSubpackageOfAnotherModuleIsRejected(t *testing.T) {
	p := run(t, map[string]string{
		"internal/claim/api.go":         claimAPI,
		"internal/claim/store/store.go": "package store\n",
		"internal/bounty/module.go":     "package bounty\n\nimport _ \"example.com/srv/internal/claim/store\"\n",
	})
	if len(p) != 1 || !strings.Contains(p[0], "only the root package") {
		t.Fatalf("got %v", p)
	}
}

func TestModuleWithoutAPIIsRejected(t *testing.T) {
	p := run(t, map[string]string{
		"internal/claim/module.go":  "package claim\n\nfunc Module() int { return 0 }\n",
		"internal/bounty/module.go": "package bounty\n\nimport \"example.com/srv/internal/claim\"\n\nvar _ = claim.Module()\n",
	})
	if len(p) != 1 || !strings.Contains(p[0], "has no api.go") {
		t.Fatalf("got %v", p)
	}
}

func TestPlatformMustNotImportModules(t *testing.T) {
	p := run(t, map[string]string{
		"internal/claim/api.go":      claimAPI,
		"internal/platform/db/db.go": "package db\n\nimport \"example.com/srv/internal/claim\"\n\nvar _ claim.Reader\n",
	})
	if len(p) != 1 || !strings.Contains(p[0], "internal/platform must not depend on a module") {
		t.Fatalf("got %v", p)
	}
}

func TestAliasedAndBlankImports(t *testing.T) {
	p := run(t, map[string]string{
		"internal/claim/api.go":     claimAPI,
		"internal/claim/module.go":  "package claim\n\nfunc Module() int { return 0 }\n",
		"internal/bounty/module.go": "package bounty\n\nimport c \"example.com/srv/internal/claim\"\n\nvar _ = c.Module()\n",
		"internal/ledger/module.go": "package ledger\n\nimport _ \"example.com/srv/internal/claim\"\n",
	})
	if len(p) != 2 || !strings.Contains(p[0], "c.Module") || !strings.Contains(p[1], "blank and dot imports") {
		t.Fatalf("got %v", p)
	}
}

func TestRealTreeIsClean(t *testing.T) {
	problems, files, err := Check("../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 || files == 0 {
		t.Fatalf("files=%d problems=%v", files, problems)
	}
}
